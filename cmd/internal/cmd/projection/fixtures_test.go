// SPDX-License-Identifier: Apache-2.0

package projection

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/goccy/go-yaml"
)

type repoFixture struct {
	file   string // relative to the repository root
	schema string
}

// loadValidFixtures reads the `expect: ok` rows of test/test-data/fixtures.yaml,
// whose files test/manifest_test.go validates against the CUE. Every one of
// them is a document the schema is meant to accept, so the generated OpenAPI
// must accept it too: where the two disagree, the projection — not the
// fixture — is wrong.
func loadValidFixtures(t *testing.T) []repoFixture {
	t.Helper()
	path := filepath.Join("../../../..", "test", "test-data", "fixtures.yaml")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("cannot read fixture manifest: %v", err)
	}
	fixtures, err := parseValidFixtures(data)
	if err != nil {
		t.Fatalf("cannot parse fixture manifest %s: %v", path, err)
	}
	return fixtures
}

func parseValidFixtures(data []byte) ([]repoFixture, error) {
	var manifest struct {
		Fixtures []struct {
			Files      []string `yaml:"files"`
			Definition string   `yaml:"definition"`
			Schema     struct {
				Expect string `yaml:"expect"`
			} `yaml:"schema"`
		} `yaml:"fixtures"`
	}
	if err := yaml.Unmarshal(data, &manifest); err != nil {
		return nil, err
	}

	var fixtures []repoFixture
	for _, row := range manifest.Fixtures {
		switch row.Schema.Expect {
		case "ok":
		case "invalid":
			continue
		default:
			return nil, fmt.Errorf("%v: unexpected schema.expect %q", row.Files, row.Schema.Expect)
		}
		if len(row.Files) != 1 || row.Files[0] == "" {
			return nil, fmt.Errorf("%v: schema outcomes are per file; want 1 non-empty file per row", row.Files)
		}
		schema, ok := strings.CutPrefix(row.Definition, "#")
		if !ok || schema == "" {
			return nil, fmt.Errorf("%s: definition %q must start with #", row.Files[0], row.Definition)
		}
		fixtures = append(fixtures, repoFixture{
			file:   row.Files[0],
			schema: schema,
		})
	}
	return fixtures, nil
}

// jsonValue reads a YAML or JSON fixture and returns it with the types
// encoding/json would produce, which is what VisitJSON expects.
func jsonValue(t *testing.T, path string) any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("cannot read fixture: %v", err)
	}
	var doc any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("cannot parse fixture: %v", err)
	}
	b, err := json.Marshal(doc)
	if err != nil {
		t.Fatalf("cannot re-encode fixture as JSON: %v", err)
	}
	var out any
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("cannot decode fixture JSON: %v", err)
	}
	return out
}

// knownFixtureGaps lists fixtures the generated document still rejects, with
// the reason. These are NOT bugs in the projection — they are places where CUE
// computes a value that OpenAPI has no way to express.
//
// evaluationlog.cue:25-28 supplies each assessment log's
// requirement.reference-id from the enclosing control:
//
//	"assessment-logs": [...{requirement: "reference-id": (control."reference-id")}]
//
// so a serialized log legitimately omits it. #EntryMapping requires
// reference-id, and relaxing that globally would weaken every other use of the
// definition (MappingDocument, EvidenceMapping) where it really is required.
// Expressing "required except when derived from an ancestor" needs a per-site
// override the projection does not have.
//
// Whether to model this differently in CUE is a schema decision, not a
// converter one. Until it is made, the gap is visible here rather than absent
// from the gate.
var knownFixtureGaps = map[string]string{
	"test/test-data/pvtr-baseline-scan.yaml":            "requirement.reference-id is derived from the control",
	"test/test-data/good-evaluation-log-unstarted.yaml": "requirement.reference-id is derived from the control",
}

// TestRepoFixturesValidateAgainstTheDocument is the gate the projection did not
// have: the coverage gates prove every CUE field reaches the document, but not
// that the result still accepts real data. A constraint can be present, well
// formed and wrong — `oneOf: [{enum: […]}, {}]` is exactly that, valid OpenAPI
// that rejects every value it names. Only running documents through the
// generated schema catches it.
func TestRepoFixturesValidateAgainstTheDocument(t *testing.T) {
	out := filepath.Join(t.TempDir(), "projection.yaml")
	writeGenerated(t, out, "", "")
	loader := openapi3.NewLoader()
	doc, err := loader.LoadFromFile(out)
	if err != nil {
		t.Fatalf("the generated document does not load as OpenAPI 3: %v", err)
	}
	if doc.Components == nil || len(doc.Components.Schemas) == 0 {
		t.Fatal("the generated document has no component schemas")
	}

	repoFixtures := loadValidFixtures(t)
	checked := 0
	for _, f := range repoFixtures {
		t.Run(filepath.Base(f.file)+"/"+f.schema, func(t *testing.T) {
			ref, ok := doc.Components.Schemas[f.schema]
			if !ok {
				t.Fatalf("schema %s is not in the generated document", f.schema)
			}
			value := jsonValue(t, filepath.Join("../../../..", filepath.FromSlash(f.file)))
			err := ref.Value.VisitJSON(value)
			if reason, known := knownFixtureGaps[f.file]; known {
				// A gap that has closed must not stay allowlisted, or the next
				// real regression here hides behind it.
				if err == nil {
					t.Errorf("this fixture now validates; remove it from knownFixtureGaps (%s)", reason)
				}
				return
			}
			if err != nil {
				t.Errorf("the CUE accepts this document but the generated schema rejects it:\n%v", err)
			}
		})
		checked++
	}
	// A typo in a path or a schema name would otherwise shrink this gate
	// silently, which is the failure mode the whole change exists to stop.
	if checked != len(repoFixtures) {
		t.Fatalf("checked %d fixtures, want %d", checked, len(repoFixtures))
	}
	if checked < 20 {
		t.Fatalf("only %d fixtures are gated; the list has been truncated", checked)
	}
}

func TestParseValidFixtures(t *testing.T) {
	t.Run("filters expect ok and strips hash", func(t *testing.T) {
		manifest := `
fixtures:
  - files: [test/test-data/good-ccc.yaml]
    definition: '#ControlCatalog'
    description: valid control catalog
    schema:
      expect: ok
  - files: [test/test-data/bad.yaml]
    definition: '#ControlCatalog'
    description: bad control catalog
    schema:
      expect: invalid
      cue-error: title
  - files: [examples/example.yaml]
    definition: '#Policy'
    description: valid policy
    schema:
      expect: ok
`
		got, err := parseValidFixtures([]byte(manifest))
		if err != nil {
			t.Fatalf("parseValidFixtures returned unexpected error: %v", err)
		}
		want := []repoFixture{
			{file: "test/test-data/good-ccc.yaml", schema: "ControlCatalog"},
			{file: "examples/example.yaml", schema: "Policy"},
		}
		if len(got) != len(want) {
			t.Fatalf("got %d fixtures, want %d: %+v", len(got), len(want), got)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("fixture[%d] = %+v, want %+v", i, got[i], want[i])
			}
		}
	})

	t.Run("rejects malformed rows", func(t *testing.T) {
		cases := []struct {
			name     string
			manifest string
		}{
			{
				name: "missing hash on definition",
				manifest: `
fixtures:
  - files: [test/test-data/good.yaml]
    definition: 'ControlCatalog'
    schema:
      expect: ok
`,
			},
			{
				name: "unexpected expect value",
				manifest: `
fixtures:
  - files: [test/test-data/good.yaml]
    definition: '#ControlCatalog'
    schema:
      expect: maybe
`,
			},
			{
				name: "multiple files on one row",
				manifest: `
fixtures:
  - files: [a.yaml, b.yaml]
    definition: '#ControlCatalog'
    schema:
      expect: ok
`,
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				if _, err := parseValidFixtures([]byte(tc.manifest)); err == nil {
					t.Fatal("expected error, got nil")
				}
			})
		}
	})
}
