package api

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestARoleDocumentMadeAfterTheCutReadsAsItStoodThen: on a converted issue, an upload under a
// role's name makes the artifact there that role's document (docs.QueueConvertedDocument) after
// the cut, and it writes what the reads at the cut take from the present rows: the row's kind, the
// node's query, which the role is read from (graphstore.ArtifactQueryRoleSQL), and for a file or an
// image its document_rooms row.
//
// Read as of the cut, a plan stored as a file and a Verification document stored as a picture
// answer as the file and the picture they were then - no role, their own room and fragment, no
// approval - and leave out their kind, which the read does not tell from their bytes, naming it
// absent. The issue read at the cut names neither as its plan or its Verification document, in
// its queries or in plan_artifact_id and verification_artifact_id, and the results read names the
// picture as no Verification document. A Verification document a roll left with no role leaves
// out the role its node gives now and names it absent, answers its kind, and is the issue's
// Verification document at the cut as it was then, by its slug. Read now, each is its role's
// document.
func TestARoleDocumentMadeAfterTheCutReadsAsItStoodThen(t *testing.T) {
	t.Parallel()
	for _, made := range []struct {
		name, project, slug, upload, role string
		// seed stores the artifact under slug on the issue as it stood before the upload, and
		// answers its id.
		seed func(t *testing.T, world *asOfThreadWorld, issueKey string) string
		// content is the upload's Markdown.
		content func(issueKey string) string
		// stored is whether the artifact was a file or a picture at the cut, else a document with
		// no role.
		stored bool
	}{
		{
			name: "a plan stored as a file", project: "ASRF", slug: "plan-md", upload: "plan.md", role: model.ArtifactRolePlan, stored: true,
			seed: func(t *testing.T, world *asOfThreadWorld, issueKey string) string {
				return seedRoleDocumentAsFile(t, world.served.deps.Store, issueKey, "plan.md", "file", "text/plain; charset=utf-8",
					[]byte("The plan, typed in an editor and saved as plan.txt.\n"))
			},
			content: func(issueKey string) string {
				return "# Plan\n\n" + planTaskServing("t1", "dispatch://"+issueKey+"/spec#b-r1")
			},
		},
		{
			name: "a Verification document stored as a picture", project: "ASRP", slug: "verification-md", upload: "verification.md",
			role: model.ArtifactRoleVerification, stored: true,
			seed: func(t *testing.T, world *asOfThreadWorld, issueKey string) string {
				return seedRoleDocumentAsFile(t, world.served.deps.Store, issueKey, "verification.md", "image", "image/png",
					pngBytes("the Verification document, drawn"))
			},
			content: func(issueKey string) string {
				return checkServing("k1", "dispatch://"+issueKey+"/spec#b-r1")
			},
		},
		{
			name: "a Verification document a roll left with no role", project: "ASRL", slug: "verification-md", upload: "verification.md",
			role: model.ArtifactRoleVerification,
			seed: func(t *testing.T, world *asOfThreadWorld, issueKey string) string {
				database := world.served.deps.Store
				var id string
				if err := database.Pool.QueryRow(context.Background(), `
					insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
					select key, project_key, 'verification-md', 'verification.md', 'doc', '{"kind":"user","id":"alice"}' from issues where key = $1
					returning id::text`, issueKey).Scan(&id); err != nil {
					t.Fatalf("store a role-less verification.md on %s: %v", issueKey, err)
				}
				seedExec(t, database, "the role-less verification.md's version 1", `
					insert into artifact_versions (artifact_id, number, markdown, authors)
					values ($1, 1, $2, '[{"kind":"user","id":"alice"}]')`, id, "# Verification\n\nWritten by the release before.\n")
				return id
			},
			content: func(issueKey string) string {
				return checkServing("k1", "dispatch://"+issueKey+"/spec#b-r1")
			},
		},
	} {
		t.Run(made.name, func(t *testing.T) {
			t.Parallel()
			world, takeCut := newAsOfThreadWorld(t, made.project)
			database := world.served.deps.Store
			issue := asOfIssue(t, world.handler, map[string]any{"project": made.project, "title": made.name, "spec": roleDocumentSpec})
			requireIssueKind(t, database, issue.Key, true)
			artifact := made.seed(t, world, issue.Key)
			cut := takeCut()
			awaitDatabasePast(t, database, cut.Time())
			asOfWrite(t, world.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
				"name": made.upload, "content": made.content(issue.Key),
			}, "alice")
			world.settle(t)

			for _, read := range []struct{ target, list, prefix string }{
				{target: "/api/v1/artifacts/" + artifact},
				{target: "/api/v1/issues/" + issue.Key + "/artifacts/" + made.slug},
				{target: "/api/v1/issues/" + issue.Key + "/artifacts", prefix: "/*"},
				{target: "/api/v1/issues/" + issue.Key, list: "artifacts", prefix: "/artifacts/*"},
			} {
				t.Run(read.target, func(t *testing.T) {
					if now := artifactObjectIn(t, world.readNow(t, read.target), read.list, artifact); now["kind"] != "doc" || now["role"] != made.role {
						t.Fatalf("%s reads now as %s, want kind doc and role %s", artifact, abbreviateValue(now), made.role)
					}
					doc, absent := world.readAt(t, read.target, cut)
					then := artifactObjectIn(t, doc, read.list, artifact)
					if role, given := then["role"]; given {
						t.Errorf("%s at the cut answers role %s; the read does not give its role then, so the answer leaves it out", artifact, abbreviateValue(role))
					}
					if !made.stored {
						if then["kind"] != "doc" || slices.Contains(absent, read.prefix+"/kind") {
							t.Errorf("%s at the cut answers kind %s and names %v absent; want kind doc, the document it was then", artifact, abbreviateValue(then["kind"]), absent)
						}
						if !slices.Contains(absent, read.prefix+"/role") {
							t.Errorf("the answer at the cut names %v absent, want %s: its node moved after the cut", absent, read.prefix+"/role")
						}
						return
					}
					if kind, given := then["kind"]; given {
						t.Errorf("%s at the cut answers kind %s; it was a file or a picture then, which the read does not tell apart, so the answer leaves it out",
							artifact, abbreviateValue(kind))
					}
					if !slices.Contains(absent, read.prefix+"/kind") {
						t.Errorf("the answer at the cut names %v absent, want %s", absent, read.prefix+"/kind")
					}
					if then["room"] != artifact || then["fragment"] != model.ArtifactFragmentOwn {
						t.Errorf("%s at the cut answers room %s and fragment %s; a file is its own room, in its own fragment, as it was then",
							artifact, abbreviateValue(then["room"]), abbreviateValue(then["fragment"]))
					}
					if approval, given := then["approval"]; given {
						t.Errorf("%s at the cut answers the approval %s; a file carries none", artifact, abbreviateValue(approval))
					}
				})
			}

			// The issue read names its plan and its Verification document in its queries and in
			// plan_artifact_id and verification_artifact_id; the results read names the
			// Verification document in verification_artifact_id.
			issueRead, roleField := "/api/v1/issues/"+issue.Key, made.role+"_artifact_id"
			t.Run(issueRead+" names its "+made.role, func(t *testing.T) {
				now, _ := world.readNow(t, issueRead).(map[string]any)
				if now[roleField] != artifact || !slices.Equal(queriesNaming(now, artifact), []string{made.role}) {
					t.Fatalf("the issue reads now %s %s and the queries %s; want %s, the %s query",
						roleField, abbreviateValue(now[roleField]), abbreviateValue(now["queries"]), artifact, made.role)
				}
				doc, _ := world.readAt(t, issueRead, cut)
				then, _ := doc.(map[string]any)
				named := queriesNaming(then, artifact)
				if made.stored {
					for _, field := range []string{"plan_artifact_id", "verification_artifact_id"} {
						if then[field] == artifact {
							t.Errorf("the issue at the cut answers %s %s, the %s it was then, which played no role", field, artifact, made.name)
						}
					}
					if len(named) > 0 {
						t.Errorf("the issue's queries at the cut name %s as its %v; it was a file or a picture then, which played no role: %s",
							artifact, named, abbreviateValue(then["queries"]))
					}
					return
				}
				if then[roleField] != artifact || !slices.Equal(named, []string{made.role}) {
					t.Errorf("the issue at the cut answers %s %s and the queries %s; want %s, the %s document its slug made it then",
						roleField, abbreviateValue(then[roleField]), abbreviateValue(then["queries"]), artifact, made.role)
				}
			})
			if made.role != model.ArtifactRoleVerification {
				return
			}
			results := issueRead + "/results"
			t.Run(results, func(t *testing.T) {
				if now, _ := world.readNow(t, results).(map[string]any); now["verification_artifact_id"] != artifact {
					t.Fatalf("the results read now names the Verification document %s, want %s", abbreviateValue(now["verification_artifact_id"]), artifact)
				}
				doc, _ := world.readAt(t, results, cut)
				then, _ := doc.(map[string]any)
				named := then["verification_artifact_id"] == artifact
				if made.stored && named {
					t.Errorf("the results read at the cut names %s the Verification document; it was a picture then, which played no role", artifact)
				}
				if !made.stored && !named {
					t.Errorf("the results read at the cut names the Verification document %s; want %s, the document its slug made it then",
						abbreviateValue(then["verification_artifact_id"]), artifact)
				}
			})
		})
	}
}

// artifactObjectIn is the object of the artifact id in doc: the answer to a read of that artifact,
// or the element of a list of artifacts, the answer itself where list is "" and else the member
// list of the answer.
func artifactObjectIn(t *testing.T, doc any, list, id string) map[string]any {
	t.Helper()
	candidates := []any{doc}
	if list != "" {
		object, _ := doc.(map[string]any)
		candidates, _ = object[list].([]any)
	} else if listed, ok := doc.([]any); ok {
		candidates = listed
	}
	for _, candidate := range candidates {
		if object, _ := candidate.(map[string]any); object["id"] == id {
			return object
		}
	}
	t.Fatalf("the answer holds no artifact %s: %s", id, abbreviateValue(doc))
	return nil
}

// queriesNaming is the name of each query of issue, an issue read's answer, that the artifact id
// reads, in the answer's order.
func queriesNaming(issue map[string]any, id string) []string {
	var named []string
	queries, _ := issue["queries"].([]any)
	for _, query := range queries {
		if object, _ := query.(map[string]any); object["artifact_id"] == id {
			name, _ := object["query"].(string)
			named = append(named, name)
		}
	}
	return named
}
