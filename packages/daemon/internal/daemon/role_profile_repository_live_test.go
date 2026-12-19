//go:build e2e

// The role-profile live proofs' reads of a repository's own role files and skills
// (role_profile_live_test.go):
//
//   - the scratch repository: the issues' repository as the stand-in GitHub serves it to the
//     daemon, from a store of git's own objects (roleProfileScratch), which holds a
//     `.legion/roles/<role>.md` with a marker of its own for every role, and a skill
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
//     where the copy holds no file for the role.
//   - the layer of Legion's own guidance: launched on Legion's own role files, each line of its own
//     of this checkout's file for the role stands in the request's repository-file part and nowhere
//     in Legion's role text.
//   - the controller of the project whose default repository it is, which is offered both skills
//     and reads each one's reference file.
//   - the run's deployment files and settings, none of which names `.legion/roles`.
//
// Each expected text is the driver's own: the files it serves, the Working with Legion section it
// cuts from Legion's composition itself (workingWithLegionOf), and the check's words for the
// precedence line (roleProfilePrecedence), so a daemon that reads, places or words any of them
// otherwise fails the read rather than agreeing with itself.
package daemon

import (
	"bytes"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
)

// ---- the scratch repository -------------------------------------------------------------------------

var roleProfileRepoRoles = []claim.Role{
	claim.RoleController, claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer,
	claim.RoleTester, claim.RoleReviewer, claim.RoleMerger,
}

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
	if !slices.Contains(roleProfileRepoRoles, role) {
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
	return held && l.spec.copy == roleProfileCopyReplace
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

// checkRepositoryRoles verifies each role file, without front matter, between Legion's role
// text and addressing. A role whose repository holds no file receives no repository part.
func (l *roleProfileLeg) checkRepositoryRoles(c *roleProfileCheck) {
	r := l.run
	for _, w := range l.claims {
		first := w.first()
		if first == nil || w.contribution == nil {
			c.failFor(w, "%s has no first request whose daemon text the prompt check found, so where its repository role file stands cannot be read", w.token)
			continue
		}
		body, held := l.roleFile(w.role)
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
			c.failFor(w, "%s's first request holds %q, of a repository role file the %s copy does not give this launch", w.token, stray, l.spec.copy)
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
			c.failFor(w, "%s's prompt holds %s between Legion's text and its addressing, where the %s reads no repository role file",
				w.token, promptShown(repository), w.role)
		default:
			c.note("%s holds no repository part (%s copy, file for the %s: %t)", w.slug, l.spec.copy, w.role, held)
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

// roleFileLines is each line of a role file's text that is the file's own, without its indent:
// one that holds a letter or a digit and is no heading and no code fence. Blank lines, headings,
// fences and a table's delimiter row are lines any markdown shares, so a role text could hold one
// with no word of the file in it.
func roleFileLines(text string) []string {
	var own []string
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "#") || strings.HasPrefix(line, "```") || strings.HasPrefix(line, "~~~") ||
			!strings.ContainsFunc(line, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
			continue
		}
		own = append(own, line)
	}
	return own
}

// roleFileLinesIn is each of lines that text holds as a whole line, its indent aside.
func roleFileLinesIn(text string, lines []string) []string {
	whole := map[string]bool{}
	for line := range strings.SplitSeq(text, "\n") {
		whole[strings.TrimSpace(line)] = true
	}
	return slices.DeleteFunc(slices.Clone(lines), func(line string) bool { return !whole[line] })
}

// checkLegionGuidance holds where each first request of the leg served this checkout's own role
// files takes its repository's guidance from: every line of its own (roleFileLines) of this
// checkout's .legion/roles/<role>.md, read now, stands whole in the request's repository-file
// part, between Legion's role text and the addressing, and none stands in Legion's role text,
// which every repository's launch shares. The file is read from the checkout, not from the copy
// the leg was served, so a copy that serves no file fails here. A file with no line of its own
// fails, since none of it could be found, and so does a leg where no launch's role has a file.
func (l *roleProfileLeg) checkLegionGuidance(c *roleProfileCheck) {
	r := l.run
	compared := 0
	for _, w := range l.claims {
		first := w.first()
		if first == nil || w.contribution == nil {
			c.failFor(w, "%s has no first request whose daemon text the prompt check found, so where its repository guidance stands cannot be read", w.token)
			continue
		}
		file := roleProfileRoleFiles + "/" + string(w.role) + ".md"
		text, err := os.ReadFile(filepath.Join(r.root, filepath.FromSlash(file)))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			c.note("%s: this checkout holds no %s, so the %s has no repository guidance to take", w.slug, file, w.role)
			continue
		case err != nil:
			c.failFor(w, "read this checkout's %s: %v", file, err)
			continue
		}
		own := roleFileLines(w.sent(string(text)))
		if len(own) == 0 {
			c.failFor(w, "this checkout's %s (%d bytes) holds no line of its own, only blank lines, headings, fences or lines with no letter or digit, so no request can be held to it", file, len(text))
			continue
		}
		compared++
		found := roleFileLinesIn(w.contribution.repository, own)
		shared := roleFileLinesIn(w.sent(l.composed(l.launchPaths(w))), own)
		w.result.Prompt["legionRoleFileLines"] = map[string]int{"own": len(own), "inRepositoryPart": len(found), "inRoleText": len(shared)}
		if len(found) < len(own) {
			missing := slices.DeleteFunc(slices.Clone(own), func(line string) bool { return slices.Contains(found, line) })
			c.failFor(w, "%s's repository-file part holds %d of the %d lines of this checkout's %s, and not %q: %s",
				w.token, len(found), len(own), file, missing[0], promptShown(w.contribution.repository))
		}
		if len(shared) > 0 {
			c.failFor(w, "%s's role text from Legion, which every repository's launch shares, holds %d lines of this checkout's %s, the first %q",
				w.token, len(shared), file, shared[0])
		}
		if len(found) == len(own) && len(shared) == 0 {
			c.note("%s: each of the %d lines of its own of this checkout's %s stands in its repository-file part, and none in Legion's role text", w.slug, len(own), file)
		}
	}
	if compared == 0 {
		c.fail("no launch of the %s leg has a role file in this checkout's %s, so no request was held to one", l.spec.name, roleProfileRoleFiles)
	}
}

// replaceHoldsItsFile holds each first request of the leg whose files say `mode: replace`: a launch
// whose role has a file holds Legion's title and its Working with Legion section, which tell the
// role its task, its handoff and its `legion` operations, and not Legion's whole role text, with the
// file's marker after them; its first message is its task; and it offers the same tools as the
// launch with no front matter (plain), whose operations its role text does not change.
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
		for _, name := range []string{"config.yml", "models.yml"} {
			sources = append(sources, read(filepath.Join(r.home, ".omp", "profiles", r.profile, "agent", name)))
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
		if !held || !slices.EqualFunc(got, want, maps.Equal[map[string]string]) {
			t.Fatalf("the store's root tree (recursive %t) lists %v; git's commit %s lists %v", recursive, got, commit, want)
		}
		for _, entry := range want {
			switch entry["type"] {
			case "tree":
				tree, _ := store.listing(entry["sha"], recursive)
				if gitTree := listed("/git/trees/" + entry["sha"] + query); !slices.EqualFunc(tree, gitTree, maps.Equal[map[string]string]) {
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
