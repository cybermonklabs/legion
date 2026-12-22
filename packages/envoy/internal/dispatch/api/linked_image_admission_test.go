package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An editor built before the image's link and link title knows neither attribute, and
// y-prosemirror removes from its copy of a document each key its schema lacks, so an edit it saved
// would write a linked image back without its link. The fleet's numbers are what tell it apart
// (docs' schemaFleet): such a page presents schema version 21 and creates up to 18
// (pmdoctest.BeforeLinkedImages*), with token "21", below the version this build creates up to, so
// a process of this build admits it read-only. So is a page from before the manifest that fetched
// this build's version and presents it with no schema_creatable. Each of the two gets the
// read-only scope, sends the update that removes the image element's link and link title, and the
// document still reads the line unchanged, in the room and through GET /text. A page of this build
// (schemapage.Query, token its version) is writable, and its edit of the paragraph's text is
// stored with the link kept.
//
// Its control is a change that makes schemaFleet.admits answer false for every page: the row of
// this build's page then fails, read-only where it must write.
func TestAnEditorBuiltBeforeLinkedImagesCannotRemoveALink(t *testing.T) {
	t.Parallel()
	const line = `[![x](i.png "t")](https://u.com "lt")`
	const spec = "Before.\n\n" + line + "\n"
	version := strconv.Itoa(pmdoc.SchemaVersion())
	for _, c := range []struct {
		name     string
		query    string
		token    string
		writable bool
	}{
		{
			name:  "an editor built before linked images",
			query: "schema_version=" + strconv.Itoa(pmdoctest.BeforeLinkedImagesSchemaVersion) + "&schema_creatable=" + strconv.Itoa(pmdoctest.BeforeLinkedImagesSchemaCreatable),
			token: strconv.Itoa(pmdoctest.BeforeLinkedImagesSchemaVersion),
		},
		{name: "a page from before the manifest that fetched this build's version", query: "schema_version=" + version, token: version},
		{name: "a page of this build", query: schemapage.Query(), token: version, writable: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			documentService, handler, _ := browserDocumentService(t)
			issue := createInteractionIssue(t, handler, "TEST", "A linked image", spec)
			artifactID := issue.PrimaryArtifactID
			if got := artifactMarkdown(t, handler, artifactID); got != spec {
				t.Fatalf("GET /text of the written document = %q, want %q", got, spec)
			}
			server := httptest.NewServer(http.HandlerFunc(documentService.ServeHTTP))
			testcleanup.Add(t, server.Close)
			peer := docstest.Dial(t, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+artifactID+"?"+c.query,
				http.Header{"X-Dispatch-User": []string{"alice"}}, artifactID, crdt.New())
			testwait.Receive(t, "the room's answer to the page's sync step 1", peer.Answers)
			scope, err := peer.AwaitAuthentication(t, c.token)
			if err != nil {
				t.Fatalf("authenticate the page with token %q: %v", c.token, err)
			}
			if want := map[bool]string{true: "read-write", false: "readonly"}[c.writable]; scope != want {
				t.Fatalf("a page presenting %s with token %q is admitted %q, want %q", c.query, c.token, scope, want)
			}

			want := spec
			if c.writable {
				want = "Before, edited.\n\n" + line + "\n"
				sendFromPeer(t, peer, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
					tree, err := pmdoc.ReadInTransaction(txn, fragment)
					if err != nil {
						return err
					}
					tree.Children[0].Children[0].Text = "Before, edited."
					return pmdoc.Update(txn, fragment, tree)
				})
			} else {
				// What the editor built before linked images saves: the image element without the
				// two keys its schema lacks.
				sendFromPeer(t, peer, removeImageLinks)
			}
			// The room answers one connection in order, so its answer to this request comes after
			// it has taken or dropped the update sent before it.
			if err := peer.AskForDocument(); err != nil {
				t.Fatalf("ask the room for its document: %v", err)
			}
			room, err := docspeer.AnswerDoc(testwait.Receive(t, "the room's answer after the page's update", peer.Answers))
			if err != nil {
				t.Fatalf("decode the room's answer: %v", err)
			}
			if got := renderDocument(t, room); got != want {
				t.Errorf("the room holds %q after the update of a page presenting %s, want %q", got, c.query, want)
			}
			if c.writable {
				waitForLiveText(t, documentService, artifactID, "Before, edited.")
			}
			if got := artifactMarkdown(t, handler, artifactID); got != want {
				t.Errorf("GET /text after the update of a page presenting %s = %q, want %q", c.query, got, want)
			}
		})
	}
}

// sendFromPeer runs change on the peer's copy of the document in one transaction, and sends the
// room the update it made, as a page's keystroke does. The fragment is taken before the
// transaction opens, as syncedPeer.transact takes it: the document's lock is held inside it.
func sendFromPeer(t *testing.T, peer *docstest.Peer, change func(*crdt.Transaction, *crdt.YXmlFragment) error) {
	t.Helper()
	fragment := peer.Doc.GetXmlFragment("prosemirror")
	var changeErr error
	if _, err := peer.Send(func(txn *crdt.Transaction) {
		changeErr = change(txn, fragment)
	}); err != nil || changeErr != nil {
		t.Fatalf("send the page's update: %v, %v", err, changeErr)
	}
}

// removeImageLinks deletes the link and link title of every image element in fragment, as
// y-prosemirror does to a node its schema gives neither attribute.
func removeImageLinks(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
	removed := 0
	var walk func(*crdt.YXmlFragment)
	walk = func(parent *crdt.YXmlFragment) {
		for _, child := range parent.Children() {
			element, isElement := child.(*crdt.YXmlElement)
			if !isElement {
				continue
			}
			if element.NodeName == "image" {
				for _, key := range []string{"link", "linkTitle"} {
					if _, held := element.GetAttributeValue(key); held {
						element.DeleteAttribute(txn, key)
						removed++
					}
				}
			}
			walk(&element.YXmlFragment)
		}
	}
	walk(fragment)
	if removed != 2 {
		return errors.New("the page's copy holds no image link and link title to remove")
	}
	return nil
}

// artifactMarkdown is the document's markdown as GET /api/v1/artifacts/{id}/text serves it.
func artifactMarkdown(t *testing.T, handler http.Handler, artifactID string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/text", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /text: status=%d body=%s", response.Code, response.Body.String())
	}
	return decodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, response).Markdown
}
