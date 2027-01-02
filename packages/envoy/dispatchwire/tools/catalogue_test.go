package tools

import "testing"

func TestTheCatalogueHoldsOnlyValidDeclarations(t *testing.T) {
	decls := All()
	for _, err := range Validate(decls) {
		t.Error(err)
	}
	t.Logf("checked %d declarations", len(decls))
}

func TestLookupFindsEachDeclarationOfTheCatalogue(t *testing.T) {
	decls := All()
	if len(decls) == 0 {
		t.Fatal("UNKNOWN: the catalogue holds zero declarations, so no lookup was checked")
	}
	for _, decl := range decls {
		found, ok := Lookup(decl.Tool)
		if !ok || found.Tool != decl.Tool {
			t.Errorf("Lookup(%q) = %q, %v", decl.Tool, found.Tool, ok)
		}
	}
	if _, ok := Lookup("dispatch_no_such_tool"); ok {
		t.Error("Lookup found a tool that no declaration names")
	}
}

// TestRecipientsAreAskedOnTheWritesWhereTypeScriptAsks holds the steps that ask a write for its
// recipients to the writes on which packages/envoy-client/src/dispatch-http.ts sends
// WRITE_RECIPIENTS_PREFERENCE: writeMilestone, deleteArtifact, unfollowAsk, followCommentThread and
// unfollowCommentThread. The raw writes of dispatch api ask too, outside the catalogue.
func TestRecipientsAreAskedOnTheWritesWhereTypeScriptAsks(t *testing.T) {
	want := map[string]bool{
		"dispatch_milestone/update-milestone":       true,
		"dispatch_artifact_delete/delete-artifact":  true,
		"dispatch_unfollow/delete-ask-follower":     true,
		"dispatch_follow/set-comment-follower":      true,
		"dispatch_unfollow/delete-comment-follower": true,
	}
	seen := 0
	for _, decl := range All() {
		for _, step := range decl.Steps {
			name := decl.Tool + "/" + step.Name
			if want[name] {
				seen++
			}
			if step.Recipients != want[name] {
				t.Errorf("%s asks for recipients: %t, want %t", name, step.Recipients, want[name])
			}
		}
	}
	if seen != len(want) {
		t.Fatalf("UNKNOWN: the catalogue declares %d of the %d steps where TypeScript asks for recipients", seen, len(want))
	}
}
