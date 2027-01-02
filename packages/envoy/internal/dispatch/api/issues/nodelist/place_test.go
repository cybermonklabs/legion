package nodelist

import "testing"

func TestANodeOpensAtItsOwnPageOrAtItsIssues(t *testing.T) {
	t.Parallel()
	issue := "CORE-1"
	const id = "11111111-1111-4111-8111-111111111111"
	for address, want := range map[string]string{
		"dispatch://CORE-1":                                   "/issues/CORE-1",
		"dispatch://CORE-1/spec":                              "/issues/CORE-1/spec",
		"dispatch://CORE-1/spec#b-ship-it":                    "/issues/CORE-1/spec#b-ship-it",
		"dispatch://CORE-1/artifact/notes-md":                 "/issues/CORE-1/artifacts/notes-md",
		"dispatch://CORE-1/artifact/plan-md":                  "/issues/CORE-1/artifacts/plan-md",
		"dispatch://CORE-1/artifact/verification-md":          "/issues/CORE-1/artifacts/verification-md",
		"dispatch://CORE-1/artifact/notes-md#b-d%C3%A9cision": "/issues/CORE-1/artifacts/notes-md#b-d%C3%A9cision",
		"dispatch://CORE/artifact/handbook-md":                "/projects/CORE/documents/handbook-md",
		"dispatch://CORE/artifact/handbook-md#b-ship-it":      "/projects/CORE/documents/handbook-md#b-ship-it",
		"dispatch://CORE/artifact/handbook-md/ask/" + id:      "/projects/CORE/documents/handbook-md?ask=" + id,
		"dispatch://CORE/artifact/handbook-md/comment/" + id:  "/projects/CORE/documents/handbook-md?comment=" + id,
		"dispatch://CORE-1/ask/" + id:                         "/issues/CORE-1/asks/" + id,
		"dispatch://CORE-1/comment/" + id + "#b-b2":           "/issues/CORE-1/comments/" + id + "#b-b2",
		"dispatch://CORE-1/message/" + id:                     "/issues/CORE-1/messages/" + id,
		"dispatch://agent/ses-1/artifact/photo-png":           "/agents/ses-1/artifacts/photo-png",
		"dispatch://agent/ses-1/artifact/notes-md#b-ship-it":  "/agents/ses-1/artifacts/notes-md#b-ship-it",
		"dispatch://CORE/component/web":                       "/projects/CORE/architecture?component=web",
		"dispatch://lens/" + id:                               "/issues/CORE-1",
		"dispatch://lens/" + id + "#b-f1":                     "/issues/CORE-1",
		"dispatch://constraint/" + id:                         "/issues/CORE-1",
	} {
		if got := hrefOf(address, &issue); got != want {
			t.Errorf("the node at %s opens at %q, want %q", address, got, want)
		}
	}
	for address, want := range map[string]string{
		"dispatch://lens/" + id:                              "",
		"dispatch://CORE/component/web":                      "/projects/CORE/architecture?component=web",
		"dispatch://agent/ses-1/artifact/photo-png":          "/agents/ses-1/artifacts/photo-png",
		"dispatch://agent/ses-1/artifact/notes-md#b-ship-it": "/agents/ses-1/artifacts/notes-md#b-ship-it",
	} {
		if got := hrefOf(address, nil); got != want {
			t.Errorf("the node of no issue at %s opens at %q, want %q", address, got, want)
		}
	}
}
