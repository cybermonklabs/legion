//go:build e2e

// Repository role files in every launch, with or without the retained profile key.

package daemon

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// ---- the repository's own role files -------------------------------------------------------------

// roleProfileRepoRoles is every role a launch of the proof takes, and roleProfileRepoRoleMissing
// the one whose file the repository does not hold: its launch shows that a role with no file gets
// no part of another's.
var roleProfileRepoRoles = []claim.Role{
	claim.RoleController, claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer,
	claim.RoleTester, claim.RoleReviewer, claim.RoleMerger,
}

const roleProfileRepoRoleMissing = claim.RoleMerger

// repoRole is the repository's .legion/roles/<role>.md, and false where it holds none.
func (r *roleProfileRun) repoRole(role claim.Role) (string, bool) {
	if role == roleProfileRepoRoleMissing || !slices.Contains(roleProfileRepoRoles, role) {
		return "", false
	}
	return "# The " + string(role) + " in this repository\n\n" + r.repoRoleMarker(role) +
		": this repository's own guidance for its " + string(role) + ".\n", true
}

// repoRoleMarker is the line that tells role's file from every other text a request carries.
func (r *roleProfileRun) repoRoleMarker(role claim.Role) string {
	return "role-profile-repo-role " + string(role) + " " + r.repoSuffix
}

// serveRepoRole answers GitHub's contents API for the repository's .legion/roles/<file>: the
// file's raw bytes where the request asks for the raw media type, its JSON with the bytes in
// base64 otherwise, and 404 for a role with no file or a ref other than the default branch's
// resolved head commit SHA. Each read is recorded.
func (r *roleProfileRun) serveRepoRole(w http.ResponseWriter, req *http.Request, file string) {
	role, isMarkdown := strings.CutSuffix(file, ".md")
	body, held := r.repoRole(claim.Role(role))
	ref := req.URL.Query().Get("ref")
	held = held && isMarkdown && ref == r.head
	r.mu.Lock()
	r.repoReads = append(r.repoReads, fmt.Sprintf("%s ref=%q accept=%q served=%t", file, ref, req.Header.Get("Accept"), held))
	r.mu.Unlock()
	if !held {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		return
	}
	if strings.Contains(req.Header.Get("Accept"), "raw") {
		w.Header().Set("Content-Type", "application/vnd.github.raw+json")
		_, _ = io.WriteString(w, body)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"type": "file", "name": file, "path": ".legion/roles/" + file, "encoding": "base64",
		"size": len(body), "content": base64.StdEncoding.EncodeToString([]byte(body)),
	})
}

// checkRepositoryRoles verifies that each role's file comes between its role text and addressing,
// with no file of another role. A role whose repository holds no file gets no repository part.
func (l *roleProfileLeg) checkRepositoryRoles(c *roleProfileCheck) {
	r := l.run
	for _, w := range l.claims {
		first := w.first()
		if first == nil || w.contribution == nil {
			c.failFor(w, "%s has no first request whose daemon text the prompt check found, so where its repository role file stands cannot be read", w.token)
			continue
		}
		body, held := r.repoRole(w.role)
		owned := held
		repository := w.contribution.repository
		w.result.Prompt["repositoryFile"] = repository
		var stray []string
		for _, role := range roleProfileRepoRoles {
			if owned && role == w.role {
				continue
			}
			if marker := r.repoRoleMarker(role); strings.Contains(string(first.body), marker) {
				stray = append(stray, marker)
			}
		}
		if len(stray) > 0 {
			c.failFor(w, "%s's first request holds %q of another role's repository file", w.token, stray)
		}
		switch {
		case owned:
			// The daemon's preamble, which says what the file does not change, then the file.
			want := w.sent(runtime.RepositoryRolePreamble + "\n\n" + strings.TrimRight(body, "\n"))
			if repository != want {
				c.failFor(w, "%s's prompt holds %s between Legion's %s text and its addressing, where the daemon's preamble and the repository's .legion/roles/%s.md go (%s)",
					w.token, promptShown(repository), w.role, w.role, promptShown(want))
				continue
			}
			c.note("%s holds the daemon's preamble and .legion/roles/%s.md after Legion's text and before its addressing", w.slug, w.role)
		case repository != "":
			c.failFor(w, "%s's prompt holds %s between Legion's text and its addressing, where the %s reads no repository role file",
				w.token, promptShown(repository), w.role)
		default:
			c.note("%s holds nothing between Legion's text and its addressing (repository file for the %s: %t)", w.slug, w.role, held)
		}
	}
	r.mu.Lock()
	served := slices.Clone(r.repoReads)
	r.mu.Unlock()
	c.note("the daemon's reads of the repository's role files so far (%d): %s", len(served), strings.Join(served, "; "))
}

// firstMessage is the text of a request's first message, joining its text blocks.
func firstMessage(m roleProfileMessages) string {
	if len(m.Messages) == 0 {
		return ""
	}
	var message struct {
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(m.Messages[0], &message) != nil {
		return string(m.Messages[0])
	}
	var text string
	if json.Unmarshal(message.Content, &text) == nil {
		return text
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(message.Content, &blocks) != nil {
		return string(message.Content)
	}
	var texts []string
	for _, block := range blocks {
		if block.Type == "text" {
			texts = append(texts, block.Text)
		}
	}
	return strings.Join(texts, "\n")
}

// latestSessionText is the text of a request's user messages from the last one its harness's
// session start wrote (a Claude Code `SessionStart` system reminder) onward: where Claude Code lists
// the skills and agent types that session offers. A resumed session's request also carries its
// earlier starts, whose lists are not this launch's. With no such message it is every user
// message's text.
func latestSessionText(m roleProfileMessages) string {
	texts := make([]string, len(m.Messages))
	from := 0
	for i, raw := range m.Messages {
		var message struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		}
		if json.Unmarshal(raw, &message) != nil || message.Role != "user" {
			continue
		}
		texts[i] = firstMessage(roleProfileMessages{Messages: []json.RawMessage{raw}})
		if strings.Contains(texts[i], "SessionStart") {
			from = i
		}
	}
	return strings.Join(texts[from:], "\n")
}
