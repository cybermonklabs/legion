//go:build e2e

// The role-profile live proofs' reads of a repository's own role files and skills
// (role_profile_live_test.go; dispatch://INFRA-6331's check c-repo-roles):
//
//   - the scratch repository: the issues' repository as the stand-in GitHub serves it to the
//     daemon, from a store of git's own objects (roleProfileScratch), which holds a
//     `.legion/roles/<role>.md` with a marker of its own for every role but the merger, and a skill
//     with a marker and a reference file under each of `.omp/skills/` and `.claude/skills/`. The
//     workspaces are git's own clones of the public repository, which holds none of these: the
//     daemon reads them through GitHub's API alone, at the commit the default branch stands at.
//     Each leg is served one copy (roleProfileLegSpec.copy): the files with no front matter, the
//     same files under front matter that says `mode: replace` or `mode: overlay`, no role file
//     and no skill at all, or this checkout's own `.legion/roles/*.md` as Legion's repository
//     holds them.
//   - where the files reach each first request: after Legion's role text and before the
//     addressing, under the daemon's line that says the file applies except for the task, the
//     handoff and the `legion` operations; under `mode: replace` in place of Legion's role text but
//     its Working with Legion section; under `mode: overlay` as with no front matter; and nowhere
//     under the legacy catalog or where the copy holds no file for the role.
//   - the layer of Legion's own guidance: launched on Legion's own role files, each role's
//     repository-specific author-verification commands, CI-lane policy and architecture-record
//     rule stand in the request's repository-file part and nowhere in Legion's role text.
//   - the controller of the project whose default repository it is, which is offered both skills
//     and reads each one's reference file.
//   - the run's deployment files and settings, none of which names `.legion/roles`, and Legion's
//     own `.legion/roles/*.md`, each a map from kinds of issue to workflow skills with the
//     repository's own rules that sends the role to no other file to learn its job.
//
// Each expected text is the driver's own: the files it serves, the Working with Legion section it
// cuts from Legion's composition itself (workingWithLegionOf), and the check's words for the
// precedence line (roleProfilePrecedence), so a daemon that reads, places or words any of them
// otherwise fails the read rather than agreeing with itself.
package daemon

//ci:reads .legion/roles/*.md checkLegionRoleFiles reads each of Legion's own role files

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
)

// ---- the scratch repository -------------------------------------------------------------------------

// roleProfileRepoRoles is every role a launch of the proof takes, and roleProfileRepoRoleMissing
// the one whose file the repository does not hold: its launch shows that a role with no file gets
// no part of another's.
var roleProfileRepoRoles = []claim.Role{
	claim.RoleController, claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer,
	claim.RoleTester, claim.RoleReviewer, claim.RoleMerger,
}

const roleProfileRepoRoleMissing = claim.RoleMerger

// roleProfileRoleFiles is where a repository keeps its role files (R14), in the proof's own words.
const roleProfileRoleFiles = ".legion/roles"

// roleProfileCopy is one copy of the scratch repository, which the stand-in GitHub serves a leg.
type roleProfileCopy string

const (
	// roleProfileCopyPlain holds each role file with no front matter.
	roleProfileCopyPlain roleProfileCopy = "plain"
	// roleProfileCopyReplace and roleProfileCopyOverlay hold the same files under front matter
	// that names that mode.
	roleProfileCopyReplace roleProfileCopy = "replace"
	roleProfileCopyOverlay roleProfileCopy = "overlay"
	// roleProfileCopyNoFiles holds no role file and no skill: a repository without them.
	roleProfileCopyNoFiles roleProfileCopy = "no-role-files"
	// roleProfileCopyLegion holds this checkout's own `.legion/roles/*.md`, as Legion's own
	// repository holds them, and no skill; the negative control legion-role-file-omitted serves
	// none of them.
	roleProfileCopyLegion roleProfileCopy = "legion-own"
)

var roleProfileCopies = []roleProfileCopy{roleProfileCopyPlain, roleProfileCopyReplace, roleProfileCopyOverlay, roleProfileCopyNoFiles, roleProfileCopyLegion}

// frontMatter is the front matter each role file of the copy opens with, "" for none.
func (served roleProfileCopy) frontMatter() string {
	if served == roleProfileCopyReplace || served == roleProfileCopyOverlay {
		return "---\nmode: " + string(served) + "\n---\n"
	}
	return ""
}

// roleProfileCopyTree is one copy as the stand-in serves it: each file by its path, and the id of
// its root tree.
type roleProfileCopyTree struct {
	files map[string]string
	root  string
}

// repoRole is the text of the repository's .legion/roles/<role>.md after its front matter, what a
// launch composes of it, and false where no copy holds one.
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

// roleProfileSkillDirs are the directories under whose `skills/` a harness finds a repository's
// skills (R14): Oh My Pi's and Claude Code's.
var roleProfileSkillDirs = []string{".omp", ".claude"}

// roleProfileSkillReference is each skill's reference file, below the skill's directory.
const roleProfileSkillReference = "references/marker.md"

// roleProfileRepoSkill is one skill of the scratch repository: the harness directory it is under,
// its name, the marker its description carries and the one its reference file holds.
type roleProfileRepoSkill struct {
	dir, name, marker, reference string
}

// newRepoSkills is the scratch repository's skill under each of roleProfileSkillDirs.
func (r *roleProfileRun) newRepoSkills() []roleProfileRepoSkill {
	skills := make([]roleProfileRepoSkill, 0, len(roleProfileSkillDirs))
	for _, dir := range roleProfileSkillDirs {
		harness := strings.TrimPrefix(dir, ".")
		skills = append(skills, roleProfileRepoSkill{
			dir: dir, name: "role-profile-" + harness + "-" + strings.ToLower(r.repoSuffix),
			marker: "role-profile-repo-skill " + harness + " " + r.repoSuffix, reference: "role-profile-repo-skill-reference " + harness + " " + r.repoSuffix,
		})
	}
	return skills
}

// path is the skill's directory in the repository.
func (s roleProfileRepoSkill) path() string { return s.dir + "/skills/" + s.name }

// url is the address the controller's read names the skill's reference file by.
func (s roleProfileRepoSkill) url() string {
	return "skill://" + s.name + "/" + roleProfileSkillReference
}

// file is the skill's SKILL.md: its name and its marked description, then a body that names its
// reference file.
func (s roleProfileRepoSkill) file() string {
	return "---\nname: " + s.name + "\ndescription: \"" + s.marker + " is the scratch repository's own skill under " + s.dir +
		"/skills, which the role-profile proof offers the controller\"\n---\n# " + s.name + "\n\nIts reference file is `" + s.url() + "`.\n"
}

// referenceFile is the skill's reference file.
func (s roleProfileRepoSkill) referenceFile() string {
	return "# The reference of " + s.name + "\n\n" + s.reference + "\n"
}

// skillNames is the name of each skill of the scratch repository.
func (r *roleProfileRun) skillNames() []string {
	names := make([]string, 0, len(r.skills))
	for _, skill := range r.skills {
		names = append(names, skill.name)
	}
	return names
}

// copyFiles is every file of the copy served, by its path: a README; under roleProfileCopyLegion
// each of this checkout's own role files, which the negative control legion-role-file-omitted
// leaves out; and under every other copy but roleProfileCopyNoFiles each role file under the copy's
// front matter and each skill's SKILL.md with its reference file, which the negative control
// skill-without-reference leaves out.
func (r *roleProfileRun) copyFiles(served roleProfileCopy) map[string]string {
	files := map[string]string{"README.md": "# The role-profile proof's scratch repository\n"}
	switch {
	case served == roleProfileCopyNoFiles:
		return files
	case served == roleProfileCopyLegion && r.control == "legion-role-file-omitted":
		fmt.Printf("   control legion-role-file-omitted: the %s copy holds none of %s/*.md\n", served, filepath.Join(r.root, roleProfileRoleFiles))
		return files
	case served == roleProfileCopyLegion:
		own, err := filepath.Glob(filepath.Join(r.root, roleProfileRoleFiles, "*.md"))
		if err != nil || len(own) == 0 {
			r.t.Fatalf("this checkout holds no %s/*.md to serve as Legion's own (%v)", roleProfileRoleFiles, err)
		}
		for _, path := range own {
			text, err := os.ReadFile(path)
			if err != nil {
				r.t.Fatal(err)
			}
			files[roleProfileRoleFiles+"/"+filepath.Base(path)] = string(text)
		}
		return files
	}
	for _, role := range roleProfileRepoRoles {
		if body, held := r.repoRole(role); held {
			files[roleProfileRoleFiles+"/"+string(role)+".md"] = served.frontMatter() + body
		}
	}
	for _, skill := range r.skills {
		files[skill.path()+"/SKILL.md"] = skill.file()
		if r.control != "skill-without-reference" {
			files[skill.path()+"/"+roleProfileSkillReference] = skill.referenceFile()
		}
	}
	return files
}

// buildScratch stores every copy of the scratch repository, writes each file to
// scratch-repository/<copy>/ of the evidence, and serves the plain copy until a leg names another.
func (r *roleProfileRun) buildScratch() {
	t := r.t
	r.skills = r.newRepoSkills()
	r.scratch = &roleProfileScratch{trees: map[string][]roleProfileTreeEntry{}, blobs: map[string][]byte{}}
	r.copies = map[roleProfileCopy]roleProfileCopyTree{}
	for _, served := range roleProfileCopies {
		files := r.copyFiles(served)
		r.copies[served] = roleProfileCopyTree{files: files, root: r.scratch.add(files)}
		for path, body := range files {
			file := filepath.Join(r.evidence, "scratch-repository", string(served), filepath.FromSlash(path))
			if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
				t.Fatal(err)
			}
			writeProofFile(t, file, body)
		}
		fmt.Printf("   the scratch repository's %s copy: %d files, root tree %s\n", served, len(files), r.copies[served].root)
	}
	r.serving = roleProfileCopyPlain
	if r.control == "skill-without-reference" {
		fmt.Printf("   control skill-without-reference: no copy holds a skill's %s\n", roleProfileSkillReference)
	}
}

// serve makes served the copy the stand-in GitHub answers for the repository, and answers its
// root tree's id.
func (r *roleProfileRun) serve(served roleProfileCopy) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.serving = served
	return r.copies[served].root
}

// roleProfileScratch is the scratch repository's objects as git stores them, by their ids: each
// tree's entries, and each blob's bytes. It is built before the stand-in serves it and only read
// after.
type roleProfileScratch struct {
	trees map[string][]roleProfileTreeEntry
	blobs map[string][]byte
}

// roleProfileTreeEntry is one entry of a tree: its name, its mode and type as git lists them
// (`100644 blob`, `040000 tree`) and its object's id.
type roleProfileTreeEntry struct {
	name, mode, kind, sha string
}

// roleProfileGitID is the id git gives an object of kind ("blob" or "tree") whose bytes are body.
func roleProfileGitID(kind string, body []byte) string {
	sum := sha1.New()
	fmt.Fprintf(sum, "%s %d\x00", kind, len(body))
	sum.Write(body)
	return hex.EncodeToString(sum.Sum(nil))
}

// add stores files, each path's content, as the trees and blobs of one commit's tree, and answers
// the root tree's id.
func (s *roleProfileScratch) add(files map[string]string) string {
	below := map[string]map[string]string{}
	var entries []roleProfileTreeEntry
	for path, content := range files {
		if name, rest, nested := strings.Cut(path, "/"); nested {
			if below[name] == nil {
				below[name] = map[string]string{}
			}
			below[name][rest] = content
			continue
		}
		sha := roleProfileGitID("blob", []byte(content))
		s.blobs[sha] = []byte(content)
		entries = append(entries, roleProfileTreeEntry{name: path, mode: "100644", kind: "blob", sha: sha})
	}
	for name, nested := range below {
		entries = append(entries, roleProfileTreeEntry{name: name, mode: "040000", kind: "tree", sha: s.add(nested)})
	}
	// git orders a tree's entries by name, a tree's name as if it ended with a slash.
	sortName := func(e roleProfileTreeEntry) string {
		if e.kind == "tree" {
			return e.name + "/"
		}
		return e.name
	}
	slices.SortFunc(entries, func(a, b roleProfileTreeEntry) int { return strings.Compare(sortName(a), sortName(b)) })
	var body bytes.Buffer
	for _, e := range entries {
		raw, _ := hex.DecodeString(e.sha)
		fmt.Fprintf(&body, "%s %s\x00", strings.TrimPrefix(e.mode, "0"), e.name)
		body.Write(raw)
	}
	sha := roleProfileGitID("tree", body.Bytes())
	s.trees[sha] = entries
	return sha
}

// listing is the tree sha as GitHub's /git/trees/<sha> lists it, and as githubtest.GitRepo lists
// it from `git ls-tree`: each entry's path, mode, type and sha, and with recursive every entry
// below it, a tree before what it holds (`ls-tree -r -t`). It is false for a sha the store holds
// no tree of.
func (s *roleProfileScratch) listing(sha string, recursive bool) ([]map[string]string, bool) {
	entries, held := s.trees[sha]
	if !held {
		return nil, false
	}
	list := []map[string]string{}
	var walk func(prefix string, entries []roleProfileTreeEntry)
	walk = func(prefix string, entries []roleProfileTreeEntry) {
		for _, e := range entries {
			list = append(list, map[string]string{"path": prefix + e.name, "mode": e.mode, "type": e.kind, "sha": e.sha})
			if recursive && e.kind == "tree" {
				walk(prefix+e.name+"/", s.trees[e.sha])
			}
		}
	}
	walk("", entries)
	return list, true
}

// ---- what the stand-in GitHub serves of the scratch repository ----------------------------------------

// serveRepoRole answers GitHub's contents API for the repository's .legion/roles/<file> in the
// copy served: the file's raw bytes where the request asks for the raw media type, its JSON with
// the bytes in base64 otherwise, and 404 for a file the copy does not hold or a ref other than the
// default branch's resolved head commit SHA. Each read is recorded.
func (r *roleProfileRun) serveRepoRole(w http.ResponseWriter, req *http.Request, file string) {
	ref := req.URL.Query().Get("ref")
	r.mu.Lock()
	served := r.serving
	body, held := r.copies[served].files[roleProfileRoleFiles+"/"+file]
	held = held && ref == r.head
	r.repoReads = append(r.repoReads, fmt.Sprintf("%s ref=%q accept=%q copy=%s served=%t", file, ref, req.Header.Get("Accept"), served, held))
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
		"type": "file", "name": file, "path": roleProfileRoleFiles + "/" + file, "encoding": "base64",
		"size": len(body), "content": base64.StdEncoding.EncodeToString([]byte(body)),
	})
}

// serveTree answers GET /git/trees/<sha>[?recursive=1] as GitHub answers it (listing): the served
// copy's root tree for the default branch's head, the commit every read of the repository is
// pinned to, and any other tree the scratch repository holds by its own id; 404 for any other sha.
// Each read is recorded.
func (r *roleProfileRun) serveTree(w http.ResponseWriter, req *http.Request, sha string) {
	recursive := req.URL.Query().Get("recursive") != ""
	r.mu.Lock()
	tree := sha
	if sha == r.head {
		tree = r.copies[r.serving].root
	}
	listing, held := r.scratch.listing(tree, recursive)
	r.treeReads = append(r.treeReads, fmt.Sprintf("tree %s recursive=%t entries=%d served=%t", sha, recursive, len(listing), held))
	r.mu.Unlock()
	if !held {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"sha": sha, "tree": listing, "truncated": false})
}

// serveBlob answers GET /git/blobs/<sha> in the blob's own bytes, as GitHub's raw media type
// answers them; 404 for a sha the scratch repository holds no blob of. Each read is recorded.
func (r *roleProfileRun) serveBlob(w http.ResponseWriter, sha string) {
	body, held := r.scratch.blobs[sha]
	r.mu.Lock()
	r.treeReads = append(r.treeReads, fmt.Sprintf("blob %s bytes=%d served=%t", sha, len(body), held))
	r.mu.Unlock()
	if !held {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		return
	}
	w.Header().Set("Content-Type", "application/vnd.github.raw")
	_, _ = w.Write(body)
}

// ---- where the role files reach each first request -----------------------------------------------------

// roleFile is what a launch of the leg composes of role's file in the copy the leg is served: its
// text after the front matter the copy gives it, and false where the copy holds none. Legion's own
// files carry no front matter.
func (l *roleProfileLeg) roleFile(role claim.Role) (string, bool) {
	text, held := l.run.copies[l.spec.copy].files[roleProfileRoleFiles+"/"+string(role)+".md"]
	return strings.TrimPrefix(text, l.spec.copy.frontMatter()), held
}

// replaces is whether w's launch reads a file that says `mode: replace`.
func (l *roleProfileLeg) replaces(w *roleProfileClaim) bool {
	_, held := l.roleFile(w.role)
	return held && l.spec.copy == roleProfileCopyReplace && l.spec.profile == config.RoleProfileRebuilt
}

// roleProfileWorkingWithLegion opens the section of Legion's composed role text that tells a role
// how it works with Legion: its task, its handoff and its `legion` operations.
const roleProfileWorkingWithLegion = "\n## Working with Legion\n"

// workingWithLegionOf is whole, a role's composition, cut to its title line and its Working with
// Legion section: what a launch keeps of Legion's role text under its file's `mode: replace`
// (R14). The driver cuts it itself from the whole composition rather than read the composer's
// own cut (prompts.Composer.WorkingWithLegion), so a composer whose cut drops the section fails
// the read.
func workingWithLegionOf(whole string) (string, error) {
	if held := strings.Count(whole, roleProfileWorkingWithLegion); held != 1 {
		return "", fmt.Errorf("the role text holds %d Working with Legion headings, where a composition holds one", held)
	}
	title, _, _ := strings.Cut(whole, "\n")
	return title + "\n" + whole[strings.Index(whole, roleProfileWorkingWithLegion):], nil
}

// launchPaths is the role text w's launch composes: its role's composition and its backend's part
// (rolePaths), and where its file says `mode: replace` that composition cut to its title and its
// Working with Legion section (workingWithLegionOf), written to legs/<leg>/<launch>-working-with-legion.md.
func (l *roleProfileLeg) launchPaths(w *roleProfileClaim) []string {
	t := l.run.t
	paths := l.rolePaths(w, l.expected)
	if !l.replaces(w) {
		return paths
	}
	whole, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	cut, err := workingWithLegionOf(string(whole))
	if err != nil {
		t.Fatalf("the %s composition %s: %v", w.role, paths[0], err)
	}
	file := filepath.Join(l.dir, w.slug+"-working-with-legion.md")
	writeProofFile(t, file, cut)
	return append([]string{file}, paths[1:]...)
}

// checkRepositoryRoles holds where the repository's role files reach each first request: under the
// rebuilt setting a launch whose role has a file in the copy served holds that file, less its front
// matter, whole between Legion's role text and its addressing, beside a line of the composition's
// own (what the file does not change), and no other file's marker; the launch of a role with no
// file holds nothing there; and under the legacy catalog no launch holds any part of any file.
func (l *roleProfileLeg) checkRepositoryRoles(c *roleProfileCheck) {
	r := l.run
	reads := l.spec.profile == config.RoleProfileRebuilt
	for _, w := range l.claims {
		first := w.first()
		if first == nil || w.contribution == nil {
			c.failFor(w, "%s has no first request whose daemon text the prompt check found, so where its repository role file stands cannot be read", w.token)
			continue
		}
		body, held := l.roleFile(w.role)
		owned := reads && held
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
			c.failFor(w, "%s's first request holds %q, of a repository role file the %s profile and the %s copy give this launch no part of", w.token, stray, l.spec.profile.Word(), l.spec.copy)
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
			c.note("%s holds the daemon's preamble and .legion/roles/%s.md (%s copy) after Legion's text and before its addressing", w.slug, w.role, l.spec.copy)
		case repository != "":
			c.failFor(w, "%s's prompt holds %s between Legion's text and its addressing, where the %s profile, for the %s, reads no repository role file",
				w.token, promptShown(repository), l.spec.profile.Word(), w.role)
		default:
			c.note("%s holds nothing between Legion's text and its addressing (%s profile, %s copy, the repository's file for the %s: %t)", w.slug, l.spec.profile.Word(), l.spec.copy, w.role, held)
		}
	}
	r.mu.Lock()
	served := slices.Clone(r.repoReads)
	r.mu.Unlock()
	c.note("the daemon's reads of the repository's role files so far (%d): %s", len(served), strings.Join(served, "; "))
}

// roleProfilePrecedence is what the line before a repository's role file says, in the check's own
// words (c-repo-roles: "the line that says the file applies except for the task, the handoff and
// the legion operations"): the text below it applies over the text above it, except for the
// role's task, its handoff and its `legion` operations. The driver holds the line to these words
// rather than to runtime.RepositoryRolePreamble, so a daemon whose line gives another precedence
// fails the read.
var roleProfilePrecedence = struct {
	below, over string
	except      []string
}{below: "the text below", over: "applies over the text above", except: []string{"task", "handoff", "`legion` operations"}}

// checkPrecedence holds the line that stands before each repository role file a launch holds: the
// section between Legion's text and the addressing is a heading, one line that says the file
// applies over Legion's text except for the task, the handoff and the `legion` operations
// (roleProfilePrecedence), and then the file.
func (l *roleProfileLeg) checkPrecedence(c *roleProfileCheck) {
	words := roleProfilePrecedence
	for _, w := range l.claims {
		body, held := l.roleFile(w.role)
		if !held {
			continue
		}
		if w.contribution == nil || w.contribution.repository == "" {
			c.failFor(w, "%s's first request holds nothing between Legion's text and its addressing, so no line there says how its .legion/roles/%s.md applies", w.token, w.role)
			continue
		}
		parts := strings.SplitN(w.contribution.repository, "\n\n", 3)
		if len(parts) < 3 || !strings.HasPrefix(parts[0], "#") {
			c.failFor(w, "%s's repository section %s is not a heading, a line and the file", w.token, promptShown(w.contribution.repository))
			continue
		}
		line := parts[1]
		below, over, except := strings.Index(strings.ToLower(line), words.below), strings.Index(line, words.over), strings.Index(line, "except")
		var missing []string
		for _, word := range words.except {
			if except < 0 || !strings.Contains(line[except:], word) {
				missing = append(missing, word)
			}
		}
		title, _, _ := strings.Cut(body, "\n")
		switch {
		case below < 0 || over < below:
			c.failFor(w, "the line before %s's .legion/roles/%s.md does not say %s %s: %s", w.token, w.role, words.below, words.over, promptShown(line))
		case len(missing) > 0:
			c.failFor(w, "the line before %s's .legion/roles/%s.md excepts no %s from the file's reach: %s", w.token, w.role, strings.Join(missing, ", "), promptShown(line))
		case !strings.HasPrefix(parts[2], w.sent(title)):
			c.failFor(w, "%s's .legion/roles/%s.md does not follow the line that says how it applies: %s", w.token, w.role, promptShown(parts[2]))
		default:
			c.note("%s: %s", w.slug, line)
		}
	}
}

// roleProfileLegionGuidance is the repository-specific guidance that the check c-repo-roles names
// in Legion's own role files, each by text that states it there and the roles whose file carries
// it: the author-verification commands, the CI-lane policy and the architecture-record rule. None
// of it belongs in Legion's role text, which every repository's launch shares.
var roleProfileLegionGuidance = []struct {
	kind, text string
	roles      []claim.Role
}{
	{kind: "the author-verification commands", text: "go -C packages/daemon test ./internal/<package>", roles: []claim.Role{claim.RoleImplementer, claim.RolePlanner}},
	{kind: "the CI-lane policy", text: "lane:<output>", roles: []claim.Role{claim.RoleImplementer, claim.RolePlanner, claim.RoleArchitect, claim.RoleReviewer}},
	{kind: "the architecture-record rule", text: ".dispatch/architecture/<id>.md", roles: []claim.Role{claim.RoleImplementer, claim.RolePlanner, claim.RoleArchitect, claim.RoleReviewer}},
}

// checkLegionGuidance holds the layer of Legion's own guidance in each first request of the leg
// served Legion's own role files: each guidance of roleProfileLegionGuidance whose roles take the
// launch's role stands in the request's repository-file part, between Legion's role text and the
// addressing, and this checkout's file for the role carries it, since that file is where Legion's
// repository keeps it; and no request holds any of it in Legion's role text.
func (l *roleProfileLeg) checkLegionGuidance(c *roleProfileCheck) {
	r := l.run
	for _, w := range l.claims {
		first := w.first()
		if first == nil || w.contribution == nil {
			c.failFor(w, "%s has no first request whose daemon text the prompt check found, so where Legion's guidance stands cannot be read", w.token)
			continue
		}
		rolePart := w.sent(l.composed(l.launchPaths(w)))
		own, _ := os.ReadFile(filepath.Join(r.root, roleProfileRoleFiles, string(w.role)+".md"))
		var held []string
		for _, g := range roleProfileLegionGuidance {
			text := w.sent(g.text)
			if strings.Contains(rolePart, text) {
				c.failFor(w, "%s's role text from Legion, which every repository's launch shares, holds %s (%q), which is Legion's repository's own", w.token, g.kind, g.text)
			}
			if !slices.Contains(g.roles, w.role) {
				continue
			}
			switch {
			case !strings.Contains(string(own), g.text):
				c.failFor(w, "this checkout's %s/%s.md holds no %s (%q), which Legion's repository keeps there", roleProfileRoleFiles, w.role, g.kind, g.text)
			case !strings.Contains(w.contribution.repository, text):
				c.failFor(w, "%s's repository-file part holds no %s (%q): %s", w.token, g.kind, g.text, promptShown(w.contribution.repository))
			default:
				held = append(held, g.kind)
			}
		}
		w.result.Prompt["legionGuidance"] = held
		if len(held) > 0 {
			c.note("%s: %s stand in its .legion/roles/%s.md part and nowhere in Legion's role text", w.slug, strings.Join(held, ", "), w.role)
		}
	}
}

// replaceHoldsItsFile holds each first request of the leg whose files say `mode: replace`: a launch
// whose role has a file holds Legion's title and its Working with Legion section, which tell the
// role its task, its handoff and its `legion` operations, and not Legion's whole role text, with the
// file's marker after them; its first message is its task; and it offers the same tools as the
// launch with no front matter (plain), whose operations its role text does not change. The merger,
// whose file the copy does not hold, holds Legion's whole role text.
func (r *roleProfileRun) replaceHoldsItsFile(c *roleProfileCheck, replace, plain *roleProfileLeg) {
	if replace == nil || plain == nil {
		c.fail("the run has no rebuilt-replace or no rebuilt leg to read")
		return
	}
	for _, w := range replace.claims {
		first := w.first()
		if first == nil {
			c.failFor(w, "%s sent no first request to read", w.token)
			continue
		}
		system := first.req.systemText()
		whole := w.sent(replace.composed(replace.rolePaths(w, replace.expected)))
		if !replace.replaces(w) {
			if !strings.Contains(system, whole) {
				c.failFor(w, "%s, whose role the copy holds no file for, does not hold Legion's whole %s text", w.token, w.role)
				continue
			}
			c.note("%s holds Legion's whole %s text: the copy holds no file for it", w.slug, w.role)
			continue
		}
		cut := w.sent(replace.composed(replace.launchPaths(w)))
		switch {
		case strings.Contains(system, whole):
			c.failFor(w, "%s's first request holds Legion's whole %s text, which its file's `mode: replace` takes the place of", w.token, w.role)
			continue
		case !strings.Contains(system, cut):
			c.failFor(w, "%s's first request holds no Working with Legion section of Legion's %s text under its title, which tells the role its task, its handoff and its `legion` operations: %s",
				w.token, w.role, promptShown(cut))
			continue
		case !strings.Contains(system, r.repoRoleMarker(w.role)):
			c.failFor(w, "%s's first request holds no marker of its .legion/roles/%s.md", w.token, w.role)
			continue
		case strings.TrimSpace(firstMessage(first.req)) == "":
			c.failFor(w, "%s's first request carries no task in its first message", w.token)
			continue
		}
		other := plain.claim(w.slug).first()
		if other == nil {
			c.failFor(w, "the %s sent no first request with no front matter to hold its tools to", w.slug)
			continue
		}
		if !slices.Equal(first.req.toolNames(), other.req.toolNames()) {
			c.failFor(w, "%s offers %v that the launch with no front matter does not, and lacks %v", w.token,
				subtract(first.req.toolNames(), other.req.toolNames()), subtract(other.req.toolNames(), first.req.toolNames()))
			continue
		}
		w.result.Prompt["replace"] = map[string]any{"workingWithLegionBytes": len(cut), "wholeBytes": len(whole)}
		c.note("%s holds Legion's Working with Legion section (%d bytes) in place of its whole %s text (%d bytes), then its file, its task and the %d tools of the launch with no front matter",
			w.slug, len(cut), w.role, len(whole), len(first.req.toolNames()))
	}
}

// overlayIsPlain holds each first request of the leg whose files say `mode: overlay` to the same
// launch with no front matter (plain): the daemon's text of the plain launch, its names spelled as
// the overlay leg's, stands whole in the overlay launch's system prompt, and both offer the same
// tools and list the same skills.
func (r *roleProfileRun) overlayIsPlain(c *roleProfileCheck, overlay, plain *roleProfileLeg) {
	if overlay == nil || plain == nil {
		c.fail("the run has no rebuilt-overlay or no rebuilt leg to read")
		return
	}
	renamed := strings.NewReplacer(plain.project, overlay.project, strings.ToLower(plain.project), strings.ToLower(overlay.project)).Replace
	for _, w := range overlay.claims {
		p := plain.claim(w.slug)
		first, other := w.first(), p.first()
		if first == nil || other == nil || p.contribution == nil {
			c.failFor(w, "the %s sent no first request under both copies whose daemon text the prompt check found", w.slug)
			continue
		}
		want := renamed(p.contribution.text)
		if system := first.req.systemText(); !strings.Contains(system, want) {
			reach := commonReach(system, want)
			c.failFor(w, "%s's first request does not hold the daemon's text of the launch with no front matter (%d bytes): it holds only its first %d bytes, then not %s",
				w.token, len(want), reach, promptShown(want[reach:]))
			continue
		}
		if !slices.Equal(first.req.toolNames(), other.req.toolNames()) {
			c.failFor(w, "%s offers %v that the launch with no front matter does not, and lacks %v", w.token,
				subtract(first.req.toolNames(), other.req.toolNames()), subtract(other.req.toolNames(), first.req.toolNames()))
			continue
		}
		listed, _ := w.result.Skills["listed"].([]string)
		plainListed, _ := p.result.Skills["listed"].([]string)
		if !slices.Equal(listed, plainListed) {
			c.failFor(w, "%s lists the skills %v, where the launch with no front matter lists %v", w.token, listed, plainListed)
			continue
		}
		c.note("%s holds the daemon's %d-byte text of the launch with no front matter, its %d tools and its %d skills", w.slug, len(want), len(first.req.toolNames()), len(listed))
	}
}

// ---- the controller's repository skills ---------------------------------------------------------------

// controllerSkills holds the controller's repository skills: its first request lists each skill
// of the scratch repository, by its name and its marked description, the one under `.omp/skills/`
// and the one under `.claude/skills/`, and each of its next requests carries the result of its own
// `read` of one skill's reference file, which the stand-in answered the turn before with
// (roleProfileRun.scripted), holding that file's marker.
func (l *roleProfileLeg) controllerSkills(c *roleProfileCheck) {
	r := l.run
	controller := l.claim("controller")
	l.awaitCount(c, controller, 1+len(r.skills))
	r.mu.Lock()
	requests := slices.Clone(controller.requests)
	reads := slices.Clone(r.treeReads)
	r.mu.Unlock()
	c.note("the stand-in GitHub's reads of the scratch repository's trees and blobs so far (%d): %s", len(reads), strings.Join(reads, "; "))
	if len(requests) == 0 {
		c.failFor(controller, "the controller sent no first request, so it was offered nothing")
		return
	}
	system := requests[0].req.systemText()
	listed, _ := ompListedSkills(system)
	result := map[string]any{"listed": listed}
	for i, skill := range r.skills {
		offered := slices.Contains(listed, skill.name) && strings.Contains(system, skill.marker)
		read := map[string]any{"skill": skill.name, "dir": skill.dir, "offered": offered}
		result[skill.dir] = read
		if !offered {
			c.failFor(controller, "the controller's first request (%s) does not offer %s from %s/skills/ with its description %q; it lists %v",
				requests[0].file, skill.name, skill.dir, skill.marker, listed)
			continue
		}
		if i+1 >= len(requests) || requests[i].toolUse == "" {
			c.failFor(controller, "the controller was not sent a read of %s: its request #%d offered no `read` tool taking a path, or it sent no request after it", skill.url(), requests[min(i, len(requests)-1)].seq)
			continue
		}
		text, isError, found := requests[i+1].req.toolResult(requests[i].toolUse)
		read["request"], read["isError"], read["bytes"] = requests[i+1].file, isError, len(text)
		switch {
		case !found:
			c.failFor(controller, "the controller's request #%d carries no result of its read of %s", requests[i+1].seq, skill.url())
		case isError || !strings.Contains(text, skill.reference):
			c.failFor(controller, "the controller's read of %s answered %s, without the reference file's marker %q", skill.url(), promptShown(text), skill.reference)
		default:
			c.note("the controller is offered %s from %s/skills/ and its read of %s holds the reference file's marker (request #%d)", skill.name, skill.dir, skill.url(), requests[i+1].seq)
		}
	}
	controller.result.RepositorySkills = result
}

// ---- the deployment's files and settings ---------------------------------------------------------------

// roleProfileSource is one file or setting of the run's deployment the search reads: its name and
// its text.
type roleProfileSource struct{ name, text string }

// deploymentSources is every file and setting the run's deployment gives the daemon and its
// launches: each leg's legion.yaml, the deployment's instructions and each leg's copy of them, the
// daemon's environment (each leg's under tmux, the driver's own, which the daemon runs in), and under
// tmux the Oh My Pi profile's files and each Claude Code launch's settings, or under kubernetes the
// pods' model route and their providers' Secret.
func (r *roleProfileRun) deploymentSources(legs []*roleProfileLeg) []roleProfileSource {
	t := r.t
	read := func(path string) roleProfileSource {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read %s for the search of the deployment's files: %v", path, err)
		}
		return roleProfileSource{path, string(text)}
	}
	sources := []roleProfileSource{read(r.instructions), {"the driver's environment", strings.Join(os.Environ(), "\n")}}
	for _, l := range legs {
		sources = append(sources, read(l.configPath), read(l.instructions))
		if !r.tmux {
			continue
		}
		sources = append(sources, roleProfileSource{"the daemon's environment in leg " + l.spec.name, strings.Join(l.daemonEnviron(), "\n")})
		for _, w := range l.claims {
			if w.backend == runtime.BackendClaude {
				sources = append(sources, read(filepath.Join(tmux.ClaudeConfigDir(l.stateDir, w.token), "settings.json")))
			}
		}
	}
	if r.tmux {
		for _, home := range []string{r.home, r.mainHome} {
			for _, name := range []string{"config.yml", "models.yml"} {
				sources = append(sources, read(filepath.Join(home, ".omp", "profiles", r.profile, "agent", name)))
			}
		}
	} else {
		sources = append(sources,
			roleProfileSource{"ConfigMap " + roleProfileRouteConfigMap + " models.yml", roleProfileModels(r.standin.url)},
			roleProfileSource{"ConfigMap " + roleProfileRouteConfigMap + " overlay.yml", roleProfileOverlay(roleProfileModel)},
			roleProfileSource{"the providers Secret's SESSION_DSN", r.sessionDSN})
	}
	return sources
}

// roleProfilePointers is the name of each source that names the repository role files' directory.
func roleProfilePointers(sources []roleProfileSource) []string {
	var named []string
	for _, source := range sources {
		if strings.Contains(source.text, roleProfileRoleFiles) {
			named = append(named, source.name)
		}
	}
	return named
}

// noDeploymentPointer searches every file and setting of the run's deployment (deploymentSources)
// for `.legion/roles`, which no deployment names for a launch to load its repository's role files
// (R14), and holds the search to a planted copy of the instructions that names it, which it must
// report.
func (r *roleProfileRun) noDeploymentPointer(c *roleProfileCheck, legs []*roleProfileLeg) {
	sources := r.deploymentSources(legs)
	if named := roleProfilePointers(sources); len(named) > 0 {
		c.fail("the deployment's files and settings name %s, which a launch loads with no pointer: %s", roleProfileRoleFiles, strings.Join(named, ", "))
	}
	planted := []roleProfileSource{{"a planted copy of the deployment's instructions", sources[0].text + "\nEach role reads its repository's " + roleProfileRoleFiles + "/<role>.md before it starts.\n"}}
	if len(roleProfilePointers(planted)) == 0 {
		c.fail("the search does not report %s in a planted copy of the instructions that names it, so its finding none is blind", roleProfileRoleFiles)
	}
	names := make([]string, 0, len(sources))
	for _, source := range sources {
		names = append(names, fmt.Sprintf("%s (%d bytes)", source.name, len(source.text)))
	}
	c.note("searched %d files and settings for %s, and a planted copy of the instructions that names it is reported: %s", len(sources), roleProfileRoleFiles, strings.Join(names, "; "))
}

// ---- Legion's own role files ---------------------------------------------------------------------------

// The read of one of Legion's own role files (readLegionRoleFile): the table that maps kinds of
// issue to the skills to invoke, one rule item, a skill's address, and the ways a line sends the
// role to another file: an `@path` import, a Markdown link to a file, or a sentence whose verb
// tells it to read, see or follow a Markdown or text file.
var (
	legionRoleTableHeader = regexp.MustCompile(`^\|\s*Kind of issue\s*\|\s*Invoke\s*\|\s*$`)
	legionRoleTableRule   = regexp.MustCompile(`^\|[\s:|-]+\|\s*$`)
	legionRoleSkillURL    = regexp.MustCompile("skill://([a-z0-9][a-z0-9-]*)[^\\s`|)]*")
	legionRoleRuleItem    = regexp.MustCompile(`^- \*\*[^*]+\*\*`)
	legionRoleImport      = regexp.MustCompile(`(?:^|\s)@(?:[\w.-]*/[\w./-]*|[\w./-]+\.md\b)`)
	legionRoleLink        = regexp.MustCompile(`\]\(([^)\s]+)\)`)
	legionRoleRead        = regexp.MustCompile(`(?i)\b(?:read|see|follow|consult|study|load|open)\b[^.!?]*?\b[\w./-]*\w\.(?:md|markdown|txt)\b`)
)

// roleProfileRoleFileMap is what the read of one of Legion's own role files found: the kinds of
// issue its table maps, each skill it names, the rules it states, and each way it is no short map.
type roleProfileRoleFileMap struct {
	kinds, rules int
	skills       []string
	problems     []string
}

// readLegionRoleFile reads text, one of Legion's own role files, as a launch composes it
// (prompts.ParseRepositoryRole): a table whose header is `| Kind of issue | Invoke |`, each row of
// which names at least one skill (`skill://<name>`) that ships (ships); after it at least one rule
// of the repository's own (a `- **<rule>**` item); and no line that sends the role to another file
// to learn its job (an `@path` import, a Markdown link to a file, or a sentence that tells it to
// read, see or follow a Markdown or text file; a skill's address is no file).
func readLegionRoleFile(text string, ships func(string) bool) roleProfileRoleFileMap {
	var m roleProfileRoleFileMap
	role, err := prompts.ParseRepositoryRole(text)
	if err != nil {
		m.problems = append(m.problems, "the daemon refuses its front matter: "+err.Error())
		return m
	}
	lines := strings.Split(role.Text, "\n")
	header := slices.IndexFunc(lines, legionRoleTableHeader.MatchString)
	end := 0
	if header < 0 || header+1 >= len(lines) || !legionRoleTableRule.MatchString(lines[header+1]) {
		m.problems = append(m.problems, "it holds no table that maps each kind of issue to the skill to invoke (`| Kind of issue | Invoke |`)")
	} else {
		for end = header + 2; end < len(lines) && strings.HasPrefix(lines[end], "|"); end++ {
			cells := strings.Split(strings.Trim(strings.TrimSpace(lines[end]), "|"), "|")
			kind, invoke := strings.TrimSpace(cells[0]), cells[len(cells)-1]
			m.kinds++
			named := legionRoleSkillURL.FindAllStringSubmatch(invoke, -1)
			if len(named) == 0 {
				m.problems = append(m.problems, fmt.Sprintf("line %d: the kind of issue %q maps to no skill (`skill://<name>`)", end+1, kind))
			}
			for _, skill := range named {
				if !ships(skill[1]) {
					m.problems = append(m.problems, fmt.Sprintf("line %d: the kind of issue %q maps to skill://%s, which ships with neither Legion nor a package pi-legion bundles", end+1, kind, skill[1]))
				}
				if !slices.Contains(m.skills, skill[1]) {
					m.skills = append(m.skills, skill[1])
				}
			}
		}
		if m.kinds == 0 {
			m.problems = append(m.problems, "its table maps no kind of issue")
		}
	}
	for i, line := range lines {
		if i >= end && legionRoleRuleItem.MatchString(line) {
			m.rules++
		}
		bare := legionRoleSkillURL.ReplaceAllString(line, "")
		if found := legionRoleImport.FindString(bare); found != "" {
			m.problems = append(m.problems, fmt.Sprintf("line %d imports %q, another file", i+1, strings.TrimSpace(found)))
		}
		for _, link := range legionRoleLink.FindAllStringSubmatch(bare, -1) {
			if !strings.HasPrefix(link[1], "http://") && !strings.HasPrefix(link[1], "https://") {
				m.problems = append(m.problems, fmt.Sprintf("line %d links %q, another file", i+1, link[1]))
			}
		}
		if found := legionRoleRead.FindString(bare); found != "" {
			m.problems = append(m.problems, fmt.Sprintf("line %d sends the role to another file: %q", i+1, found))
		}
	}
	if m.rules == 0 {
		m.problems = append(m.problems, "it states no rule of the repository's own (a `- **<rule>**` item after its table)")
	}
	return m
}

// roleProfileShips is whether a skill of a name ships to Legion's roles: one of Legion's own
// (skills/<name>/SKILL.md) or one of a package that pi-legion bundles under its node_modules, each a
// source the role skill table names. A package that `bun install` has not installed fails the
// test, naming it.
func roleProfileShips(t *testing.T, root string) func(string) bool {
	t.Helper()
	var table map[string]json.RawMessage
	readJSON(t, filepath.Join(root, "packages", "pi-shared", "src", "role-skills.json"), &table)
	dirs := []string{filepath.Join(root, "skills")}
	for row, raw := range table {
		if row == "//" {
			continue
		}
		var sources map[string][]string
		if err := json.Unmarshal(raw, &sources); err != nil {
			t.Fatalf("the role skill table's row %s: %v", row, err)
		}
		for source := range sources {
			dir := filepath.Join(root, "packages", "pi-legion", "node_modules", source, "skills")
			if source == "legion" || slices.Contains(dirs, dir) {
				continue
			}
			if _, err := os.Stat(dir); err != nil {
				t.Fatalf("the skill package %s that the role skill table names is not installed (`bun install` at %s): %v", source, root, err)
			}
			dirs = append(dirs, dir)
		}
	}
	return func(name string) bool {
		for _, dir := range dirs {
			if _, err := os.Stat(filepath.Join(dir, name, "SKILL.md")); err == nil {
				return true
			}
		}
		return false
	}
}

// checkLegionRoleFiles reads each of Legion's own `.legion/roles/*.md` at root (readLegionRoleFile)
// and fails each problem it finds, then holds the read to two planted copies of the first file,
// which it must refuse: one with a line that sends the role to another file to learn its job, and
// one without its table.
func checkLegionRoleFiles(root string, ships func(string) bool, note, fail func(format string, args ...any)) {
	files, err := filepath.Glob(filepath.Join(root, roleProfileRoleFiles, "*.md"))
	if err != nil || len(files) == 0 {
		fail("%s holds no %s/*.md (%v)", root, roleProfileRoleFiles, err)
		return
	}
	var first string
	for _, file := range files {
		text, err := os.ReadFile(file)
		if err != nil {
			fail("read %s: %v", file, err)
			continue
		}
		if first == "" {
			first = string(text)
		}
		m := readLegionRoleFile(string(text), ships)
		for _, problem := range m.problems {
			fail("%s: %s", filepath.Join(roleProfileRoleFiles, filepath.Base(file)), problem)
		}
		if len(m.problems) == 0 {
			note("%s maps %d kinds of issue to the skills %v and states %d rules of the repository's own, sending the role to no other file",
				filepath.Join(roleProfileRoleFiles, filepath.Base(file)), m.kinds, m.skills, m.rules)
		}
	}
	if first == "" {
		return
	}
	pointer := first + "\n- **Your job.** Read `docs/legion-role.md` to learn the rest of your job.\n"
	if m := readLegionRoleFile(pointer, ships); !slices.ContainsFunc(m.problems, func(p string) bool { return strings.Contains(p, "sends the role to another file") }) {
		fail("the read does not refuse a planted copy of %s that sends the role to another file to learn its job (%v), so its finding none is blind", files[0], m.problems)
	}
	var unmapped []string
	for line := range strings.SplitSeq(first, "\n") {
		if !strings.HasPrefix(line, "|") {
			unmapped = append(unmapped, line)
		}
	}
	if m := readLegionRoleFile(strings.Join(unmapped, "\n"), ships); !slices.ContainsFunc(m.problems, func(p string) bool { return strings.Contains(p, "holds no table") }) {
		fail("the read does not refuse a planted copy of %s without its table (%v), so its finding a map is blind", files[0], m.problems)
	}
}

// legionRoleFiles is checkLegionRoleFiles on this checkout, as a check of the run.
func (r *roleProfileRun) legionRoleFiles(c *roleProfileCheck) {
	checkLegionRoleFiles(r.root, roleProfileShips(r.t, r.root), c.note, c.fail)
}

// Each of Legion's own role files is a short map from kinds of issue to workflow skills that ship,
// with rules of the repository's own, and sends the role to no other file to learn its job: the
// static part of c-repo-roles, which the role-profile proofs also run as a check of their own
// (legions-own-role-files-map-kinds-of-issue-to-skills-and-send-to-no-other-file). It needs the
// checkout's node_modules (`bun install`), which hold the community skills.
func TestLegionsOwnRoleFilesMapKindsOfIssueToSkills(t *testing.T) {
	t.Parallel()
	root := os.Getenv(testbuild.RootEnv)
	if root == "" {
		root = proofCheckoutRoot(t)
	}
	checkLegionRoleFiles(root, roleProfileShips(t, root), t.Logf, t.Errorf)
}

// The scratch repository's trees and blobs are git's own: the same files committed to a real git
// repository (githubtest.GitRepo) list as the same entries under the same ids through the routes
// the daemon reads, a tree's and a commit's, recursive or not, and each blob answers the same bytes.
func TestTheRoleProfileScratchRepositoryHoldsGitsOwnTreesAndBlobs(t *testing.T) {
	t.Parallel()
	files := map[string]string{
		"README.md":                           "# widgets\n",
		".legion/roles/architect.md":          "---\nmode: replace\n---\n# The architect\n",
		".omp/skills/alpha/SKILL.md":          "---\nname: alpha\n---\n# alpha\n",
		".omp/skills/alpha/references/one.md": "one\n",
		".claude/skills/beta/SKILL.md":        "---\nname: beta\n---\n# beta\n",
		".claude/skills/beta/references/b.md": "b\n",
		".claude/skills/beta-two/SKILL.md":    "# beta-two\n",
		".claude/skills/beta.txt":             "a file that sorts after beta-two/ and before beta/\n",
		".claude/settings.local.json":         "{}\n",
		"docs/a/b/c.md":                       "deep\n",
	}
	repo := githubtest.GitRepository(t, "acme", "widgets", "main")
	commit := repo.Commit(t, "main", files, "The scratch repository's files")
	store := &roleProfileScratch{trees: map[string][]roleProfileTreeEntry{}, blobs: map[string][]byte{}}
	root := store.add(files)
	gitHub := func(path string) (int, []byte) {
		recorder := httptest.NewRecorder()
		if !repo.Handler(recorder, httptest.NewRequest(http.MethodGet, "/repos/acme/widgets"+path, nil)) {
			t.Fatalf("the git repository's handler does not answer %s", path)
		}
		return recorder.Code, recorder.Body.Bytes()
	}
	listed := func(path string) []map[string]string {
		code, body := gitHub(path)
		var answer struct {
			Tree []map[string]string `json:"tree"`
		}
		if code != http.StatusOK || json.Unmarshal(body, &answer) != nil {
			t.Fatalf("GET %s answered %d %s", path, code, body)
		}
		return answer.Tree
	}
	for _, recursive := range []bool{false, true} {
		query := ""
		if recursive {
			query = "?recursive=1"
		}
		want := listed("/git/trees/" + commit + query)
		got, held := store.listing(root, recursive)
		if !held || !slices.EqualFunc(got, want, func(a, b map[string]string) bool { return fmt.Sprint(a) == fmt.Sprint(b) }) {
			t.Fatalf("the store's root tree (recursive %t) lists %v; git's commit %s lists %v", recursive, got, commit, want)
		}
		for _, entry := range want {
			switch entry["type"] {
			case "tree":
				tree, _ := store.listing(entry["sha"], recursive)
				if gitTree := listed("/git/trees/" + entry["sha"] + query); !slices.EqualFunc(tree, gitTree, func(a, b map[string]string) bool { return fmt.Sprint(a) == fmt.Sprint(b) }) {
					t.Fatalf("the store's tree %s (%s, recursive %t) lists %v; git's lists %v", entry["sha"], entry["path"], recursive, tree, gitTree)
				}
			case "blob":
				if code, body := gitHub("/git/blobs/" + entry["sha"]); code != http.StatusOK || !bytes.Equal(body, store.blobs[entry["sha"]]) {
					t.Fatalf("the blob %s (%s) is %q in the store and %d %q in git", entry["sha"], entry["path"], store.blobs[entry["sha"]], code, body)
				}
			}
		}
	}
}
