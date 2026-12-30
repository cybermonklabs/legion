package api

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
)

//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAFootnoteParseAfterASchemaInstallAnswersTheInstalledSchemasNesting(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	tree, err := pmdoc.ParseRendering("- An item.\n\n  :::callout{#c1}\n  Inside the callout.\n  :::\n")
	if err != nil {
		t.Fatal(err)
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatal(err)
	}
	before := mustFootnoteParse(t, markdown, "document", true)
	if len(before.Nested) == 0 {
		t.Fatalf("before the install the parse of %q places no nested block, so the row proves nothing", markdown)
	}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatalf("install the schema that makes callout's kind creatable: %v", err)
	}
	installed, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		t.Fatal(err)
	}
	want := nestedBlocks(markdown, installed)
	if slices.Equal(want, before.Nested) {
		t.Fatalf("the install leaves the nested blocks of %q as they were, %v, so the row proves nothing", markdown, want)
	}
	if got := mustFootnoteParse(t, markdown, "document", true).Nested; !slices.Equal(got, want) {
		t.Errorf("after the install the parse places the nested blocks %v, want the installed schema's %v", got, want)
	}
}

func mustFootnoteParse(tb testing.TB, markdown, artifactID string, ranged bool) footnoteParse {
	tb.Helper()
	parse, err := footnoteParseOf(tb.Context(), markdown, artifactID, ranged)
	if err != nil {
		tb.Fatalf("parse the document's footnotes: %v", err)
	}
	return parse
}

//nolint:paralleltest // It installs the process-wide block schema during complete read preparation.
func TestAFootnoteParsePublishesOnlyItsAcceptedResponseAttempt(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	for _, moves := range []int{1, 2} {
		name := "one install"
		if moves == 2 {
			name = "two installs"
		}
		t.Run(name, func(t *testing.T) {
			if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
				t.Fatal(err)
			}
			markdown := "- A nested " + name + ".\n\n  :::callout{#c1}\n  A note[^staged].\n  :::\n\n[^staged]: Its definition.\n"
			sum := pmdoc.TextSum(markdown)
			footnoteParses.DeleteFunc(func(key footnoteParseKey) bool { return key.sum == sum })
			t.Cleanup(func() { footnoteParses.DeleteFunc(func(key footnoteParseKey) bool { return key.sum == sum }) })
			var schemas []pmdoc.Schema
			attempts := 0
			parse, _, err := prepareDisplayResponse(t.Context(), func(ctx context.Context, schema pmdoc.Schema) (footnoteParse, error) {
				attempts++
				schemas = append(schemas, schema)
				parsed, err := readFootnoteParse(ctx, markdown, true, true)
				if err != nil {
					return footnoteParse{}, err
				}
				if _, held := footnoteParses.Get(footnoteParseKey{sum: sum, schema: schema, ranged: true}); held {
					t.Error("a footnote parse published before its response was accepted")
				}
				if attempts <= moves {
					since := 1
					if attempts == 2 {
						since = pmdoc.BuiltSchemaVersion() + 1
					}
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, since)); err != nil {
						t.Fatal(err)
					}
				}
				return parsed, nil
			})
			if attempts != 2 {
				t.Fatalf("attempts=%d error=%v, want two complete attempts", attempts, err)
			}
			for index, schema := range schemas {
				_, held := footnoteParses.Get(footnoteParseKey{sum: sum, schema: schema, ranged: true})
				if want := moves == 1 && index == 1; held != want {
					t.Errorf("attempt %d held=%t, want %t", index+1, held, want)
				}
			}
			if moves == 2 {
				if !errors.Is(err, pmdoc.ErrSchemaChangedTwice) || parse.Read {
					t.Fatalf("two installs: parse=%+v error=%v, want no parse and the exhausted outer budget", parse, err)
				}
			} else if err != nil || !parse.Read || !slices.Equal(parse.Defined, []string{"staged"}) {
				t.Fatalf("one install: parse=%+v error=%v, want the accepted footnote definition", parse, err)
			}
		})
	}
}

//nolint:paralleltest // It installs the process-wide block schema before a nested parse.
func TestAFootnoteParseDoesNotReadANewerSchemaInsideACapturedAttempt(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	schema := pmdoc.ServedSchema()
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(t.Context(), displaySchemaKey{}, &displaySchemaState{schema: schema, pinned: true})
	parse, err := readFootnoteParse(ctx, "A captured note[^captured].\n\n[^captured]: Its definition.\n", true, true)
	if !errors.Is(err, docs.ErrSchemaChangedDuringRead) || parse.Read {
		t.Fatalf("nested parse=%+v error=%v, want the captured attempt refused without a newer-schema parse", parse, err)
	}
}
