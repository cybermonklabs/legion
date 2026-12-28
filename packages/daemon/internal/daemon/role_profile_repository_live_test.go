//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/phase"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

var roleProfileRepoRoles = []claim.Role{
	claim.RoleController, claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer,
	claim.RoleTester, claim.RoleReviewer, claim.RoleMerger,
}

const roleProfileRoleFiles = ".legion/roles"

type roleProfileCopy string

const (
	roleProfileCopyPlain   roleProfileCopy = "plain"
	roleProfileCopyReplace roleProfileCopy = "replace"
	roleProfileCopyOverlay roleProfileCopy = "overlay"
	roleProfileCopyNoFiles roleProfileCopy = "no-role-files"
	roleProfileCopyLegion  roleProfileCopy = "legion-own"
	roleProfileCopyTyped   roleProfileCopy = "typed-repository-roles"
)

const (
	roleProfileAddedType = "curation"
	typedRolePod         = "ROLE_PROFILE_FIXTURE_POD"
	typedRoleCommon      = "ROLE_PROFILE_FIXTURE_COMMON"
	typedRolePlanning    = "ROLE_PROFILE_FIXTURE_MAKE_A_PLAN"
	typedRoleWriting     = "ROLE_PROFILE_FIXTURE_WRITE_THE_CHANGE"
	typedRoleTesting     = "ROLE_PROFILE_FIXTURE_EXERCISE_THE_CHANGE"
	typedRoleReview      = "ROLE_PROFILE_FIXTURE_REVIEW_THE_CHANGE"
)

var typedRepositoryRoles = []struct {
	name string
	typ  stepplan.Type
	part string
}{
	{name: "outliner", typ: "planning", part: typedRolePlanning},
	{name: "builder", typ: "implementation", part: typedRoleWriting},
	{name: "prober", typ: "testing", part: typedRoleTesting},
	{name: "critic", typ: "review", part: typedRoleReview},
	{name: "designer", typ: "design"},
	{name: "curator", typ: roleProfileAddedType},
}

func typedRepositoryRoleLaunches() []roleProfileRole {
	roles := make([]roleProfileRole, 0, len(typedRepositoryRoles))
	for i, role := range typedRepositoryRoles {
		roles = append(roles, roleProfileRole{slug: role.name, issue: i + 1, role: claim.Role(role.name), row: string(role.typ), phase: phase.Step})
	}
	return roles
}

//nolint:paralleltest // fixtureenv.Live restores the operator's environment.
func TestRepositoryRolesSendTheirTypedPartsInTheFirstRequestLive(t *testing.T) {
	fixtureenv.Live(t)
	r := newRoleProfileRun(t, roleProfileCopyTyped)
	defer r.writeReport()
	l := r.newLeg(roleProfileLegSpec{name: string(roleProfileCopyTyped), profile: "rebuilt", copy: roleProfileCopyTyped})
	defer l.stop()
	r.check(l.spec.name+"-boot", l.boot)

	parts := []struct{ file, marker string }{
		{"pod.md", typedRolePod},
		{"planner.md", typedRolePlanning},
		{"implementer.md", typedRoleWriting},
		{"tester.md", typedRoleTesting},
		{"reviewer.md", typedRoleReview},
		{"common.md", typedRoleCommon},
	}
	for _, part := range parts {
		writeRolePartFixture(t, l.stateDir, part.file, part.marker)
	}
	for _, role := range typedRepositoryRoles {
		w := l.claim(role.name)
		r.check(l.spec.name+"-"+string(role.typ), func(c *roleProfileCheck) {
			l.release(w)
			l.awaitFirst(c, w, 0)
			if first := w.first(); first != nil {
				system := first.req.systemText()
				position := -1
				for _, marker := range []string{typedRolePod, role.part, r.repoRoleMarker(w.role), typedRoleCommon} {
					if marker == "" {
						continue
					}
					at := strings.Index(system, marker)
					if copies := strings.Count(system, marker); copies != 1 {
						c.failFor(w, "the first request holds %d copies of fixture marker %q, want one (%s)", copies, marker, first.file)
						continue
					}
					if at <= position {
						c.failFor(w, "fixture marker %q is out of order in the first request (%s)", marker, first.file)
					}
					position = at
				}
				for _, part := range parts[1 : len(parts)-1] {
					if part.marker != role.part && strings.Contains(system, part.marker) {
						c.failFor(w, "the first request holds the unrelated fixture marker %q (%s)", part.marker, first.file)
					}
				}
			}
			l.stopClaim(c, w)
		})
	}
}

func (l *roleProfileLeg) seedTypedRepositoryRoles(c *roleProfileCheck) {
	r := l.run
	ctx := r.t.Context()
	var names []string
	for _, w := range l.claims {
		names = append(names, string(w.role))
	}
	tokens := roleTokens{}
	branches := newDefaultBranches(tokens, nil, r.github, time.Minute, time.Now)
	files := newRepositoryRoles(tokens, nil, r.github, branches, l.project, nil, time.Now, quietLogger())
	roles, refused, err := files.definitions(ctx, r.repo, r.branch, names)
	if err != nil || len(refused) != 0 || len(roles) != len(names) {
		r.t.Fatalf("read %d definitions from the scratch repository: got %d, refusals %v, error %v", len(names), len(roles), refused, err)
	}
	records := record.NewStore()
	proof := liveProof{t: r.t, records: records}
	engine := workflow.New(records, engineConfig(l.cfg, "", nil), quietLogger(), workflowtest.Core)
	if err := seedTransact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		ctx = engine.OpenFact(ctx)
		for _, role := range roles {
			w := l.claim(role.Name)
			issue := record.Issue{
				Key: w.issue, Tree: w.tree, Project: l.project, Repo: r.repo.String(), GitHubRepo: r.repo.String(),
				DefaultBranch: r.branch, Title: "repository role proof for " + role.Name, Generation: 1, Phase: phase.Admitted,
				Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true,
			}
			l.board.show(issue.Key, issue.Status)
			if _, err := seedIssueAt(ctx, tx, records, issue, phase.Admitted); err != nil {
				return err
			}
			if err := proof.admit(ctx, tx, issue.Key); err != nil {
				return err
			}
			owner, err := claim.NewToken(l.ptoken, issue.Key, claim.RoleArchitect)
			if err != nil {
				return err
			}
			version := record.PlanVersion{Issue: issue.Key, Generation: 1, Version: 1, Source: record.PlanSourceOwner,
				ArtifactID: "plan-" + issue.Key, GivenBy: owner, GivenAt: time.Now().UTC()}
			task := record.PlanTask{Issue: issue.Key, Generation: 1, Task: "default", PlanVersion: 1,
				BlockText: "Read the scratch repository and report what you find.", State: record.TaskWaiting}
			steps := []record.PlanStep{
				{Issue: issue.Key, Generation: 1, Task: task.Task, Position: 1, Role: role.Name, Type: role.Type},
				{Issue: issue.Key, Generation: 1, Task: task.Task, Position: 2, Role: "implementer", Type: stepplan.TypeImplementation},
			}
			if err := records.PutPlan(ctx, tx, version, []record.PlanTask{task}, record.NameAgents(nil, nil, nil, steps)); err != nil {
				return err
			}
			if err := records.PutPlanRoles(ctx, tx, issue.Key, 1, 1, []record.PlanRole{{
				Issue: issue.Key, Generation: 1, PlanVersion: 1, Role: role.Name, Type: role.Type, Model: role.Model, Prompt: role.Prompt,
			}}); err != nil {
				return err
			}
			if err := engine.StartFirstPhase(ctx, tx, issue, nil); err != nil {
				return err
			}
		}
		return engine.SettleFact(ctx, tx)
	}); err != nil {
		r.t.Fatalf("queue the repository roles' first steps: %v", err)
	}
	for _, w := range l.claims {
		if _, err := r.st.OpenTreeLifecycle(ctx, l.ptoken, w.tree, treelifecycle.AuthorityWorkflow); err != nil {
			r.t.Fatalf("open the lifecycle of %s: %v", w.tree, err)
		}
	}
	c.note("loaded %d repository role files at %s and queued their first steps", len(roles), r.head)
}

var roleProfileCopies = []roleProfileCopy{roleProfileCopyPlain, roleProfileCopyReplace, roleProfileCopyOverlay, roleProfileCopyNoFiles, roleProfileCopyLegion}

func (served roleProfileCopy) frontMatter() string {
	if served == roleProfileCopyReplace || served == roleProfileCopyOverlay {
		return "---\nmode: " + string(served) + "\n---\n"
	}
	return ""
}

type roleProfileCopyTree struct {
	files map[string]string
	root  string
}

func (r *roleProfileRun) repoRole(role claim.Role) (string, bool) {
	if !slices.Contains(roleProfileRepoRoles, role) {
		return "", false
	}
	body := "# The " + string(role) + " in this repository\n\n" + r.repoRoleMarker(role) +
		": this repository's own guidance for its " + string(role) + ".\n"
	if role == claim.RoleArchitect {
		body += repositoryLayerMarker + "\n"
	}
	return body, true
}

const repositoryLayerMarker = "REPO_ONLY_11402_Q36K5Y8V"

func (r *roleProfileRun) checkRepositoryLayerIsolation(onBoot, onOverlay *roleProfileClaim) {
	r.t.Helper()
	plain, with := onBoot.first(), onOverlay.first()
	if plain == nil || with == nil {
		r.t.Fatal("both actual architect model requests are required")
	}
	fixture, supplied := r.repoRole(onOverlay.role)
	if !supplied || strings.Count(fixture, repositoryLayerMarker) != 1 {
		r.t.Fatal("the scratch repository did not supply exactly one independent marker")
	}
	prefix, rest, hasFixture := strings.Cut(with.req.systemText(), strings.TrimSpace(onOverlay.sent(fixture)))
	r.check("repository-layer-overlay-keeps-fixture", func(c *roleProfileCheck) {
		if !hasFixture {
			c.failFor(onOverlay, "overlay request did not carry the supplied repository fixture body")
			return
		}
		c.note("the actual overlay request includes the complete supplied repository fixture: %s", with.file)
	})
	plainCopies := strings.Count(plain.req.systemText(), repositoryLayerMarker)
	outsideCopies := strings.Count(prefix, repositoryLayerMarker) + strings.Count(rest, repositoryLayerMarker)
	r.check("repository-layer-generic-has-no-fixture-guidance", func(c *roleProfileCheck) {
		if !hasFixture {
			c.fail("cannot separate the layers without the overlay fixture body")
			return
		}
		proof, err := json.MarshalIndent(map[string]any{
			"marker": repositoryLayerMarker, "noFilesRequest": plain.file, "overlayRequest": with.file,
			"overlayFixturePresent": hasFixture, "noFilesOccurrences": plainCopies, "overlayOutsideFixtureOccurrences": outsideCopies,
		}, "", "  ")
		if err != nil {
			c.fail("encode repository layer evidence: %v", err)
			return
		}
		writeProofFile(r.t, filepath.Join(r.evidence, "repository-layer.json"), string(proof))
		if plainCopies != 0 || outsideCopies != 0 {
			c.fail("repository fixture marker outside the repository layer: no-files=%d overlay-outside-fixture=%d", plainCopies, outsideCopies)
			return
		}
		c.note("the marker appears only in the overlay's repository body")
	})
}

func (r *roleProfileRun) repoRoleMarker(role claim.Role) string {
	return "role-profile-repo-role " + string(role) + " " + r.repoSuffix
}

var roleProfileSkillDirs = []string{".omp", ".claude"}

const roleProfileSkillReference = "references/marker.md"

type roleProfileRepoSkill struct {
	dir, name, marker, reference string
}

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

func (s roleProfileRepoSkill) path() string { return s.dir + "/skills/" + s.name }

func (s roleProfileRepoSkill) url() string {
	return "skill://" + s.name + "/" + roleProfileSkillReference
}

func (s roleProfileRepoSkill) file() string {
	return "---\nname: " + s.name + "\ndescription: \"" + s.marker + " is the scratch repository's own skill under " + s.dir +
		"/skills, which the role-profile proof offers the controller\"\n---\n# " + s.name + "\n\nIts reference file is `" + s.url() + "`.\n"
}

func (s roleProfileRepoSkill) referenceFile() string {
	return "# The reference of " + s.name + "\n\n" + s.reference + "\n"
}

func (r *roleProfileRun) skillNames() []string {
	names := make([]string, 0, len(r.skills))
	for _, skill := range r.skills {
		names = append(names, skill.name)
	}
	return names
}

func (r *roleProfileRun) copyFiles(served roleProfileCopy) map[string]string {
	files := map[string]string{"README.md": "# The role-profile proof's scratch repository\n"}
	switch {
	case served == roleProfileCopyNoFiles:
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
	case served == roleProfileCopyTyped:
		for _, role := range typedRepositoryRoles {
			path := roleProfileRoleFiles + "/" + role.name + ".md"
			files[path] = fmt.Sprintf("---\ntype: %s\n---\n# %s\n", role.typ, r.repoRoleMarker(claim.Role(role.name)))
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

func (r *roleProfileRun) buildScratch(copies []roleProfileCopy) {
	t := r.t
	r.skills = r.newRepoSkills()
	r.scratch = &roleProfileScratch{trees: map[string][]roleProfileTreeEntry{}, blobs: map[string][]byte{}}
	r.copies = map[roleProfileCopy]roleProfileCopyTree{}
	if len(copies) == 0 {
		copies = roleProfileCopies
	}
	for _, served := range copies {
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
	r.serving = copies[0]
	if r.control == "skill-without-reference" {
		fmt.Printf("   control skill-without-reference: no copy holds a skill's %s\n", roleProfileSkillReference)
	}
}

func (r *roleProfileRun) serve(served roleProfileCopy) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.serving = served
	return r.copies[served].root
}

type roleProfileScratch struct {
	trees map[string][]roleProfileTreeEntry
	blobs map[string][]byte
}

type roleProfileTreeEntry struct {
	name, mode, kind, sha string
}

func roleProfileGitID(kind string, body []byte) string {
	sum := sha1.New()
	fmt.Fprintf(sum, "%s %d\x00", kind, len(body))
	sum.Write(body)
	return hex.EncodeToString(sum.Sum(nil))
}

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

func (r *roleProfileRun) serveRepoRoleDirectory(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	files := r.copies[r.serving].files
	r.mu.Unlock()
	var entries []map[string]any
	if req.URL.Query().Get("ref") == r.head {
		for path, body := range files {
			name, role := strings.CutPrefix(path, roleProfileRoleFiles+"/")
			if role {
				entries = append(entries, map[string]any{"name": name, "type": "file", "size": len(body)})
			}
		}
	}
	if len(entries) == 0 {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		return
	}
	_ = json.NewEncoder(w).Encode(entries)
}

func (r *roleProfileRun) serveRepoRole(w http.ResponseWriter, req *http.Request, file string) {
	ref := req.URL.Query().Get("ref")
	r.mu.Lock()
	served := r.serving
	body, held := r.copies[served].files[roleProfileRoleFiles+"/"+file]
	held = held && ref == r.head
	if served == roleProfileCopyLegion && r.control == "legion-role-file-omitted" {
		held = false
	}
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

func (l *roleProfileLeg) roleFile(role claim.Role) (string, bool) {
	text, held := l.run.copies[l.spec.copy].files[roleProfileRoleFiles+"/"+string(role)+".md"]
	return strings.TrimPrefix(text, l.spec.copy.frontMatter()), held
}

func (l *roleProfileLeg) replaces(w *roleProfileClaim) bool {
	_, held := l.roleFile(w.role)
	return held && l.spec.copy == roleProfileCopyReplace
}

func roleProfileSharedParts(role claim.Role) []string {
	if role == claim.RoleController {
		return []string{"common.md", "controller-headless.md"}
	}
	if role == claim.RoleArchitect {
		return []string{"architect-operations.md", "pod.md", "common.md"}
	}
	return []string{"pod.md", "common.md"}
}

func replacedText(composer *prompts.Composer, role claim.Role) (string, error) {
	var texts []string
	for _, part := range roleProfileSharedParts(role) {
		text, err := os.ReadFile(composer.Part(part))
		if err != nil {
			return "", err
		}
		texts = append(texts, strings.TrimRight(string(text), "\n"))
	}
	return strings.Join(texts, "\n\n") + "\n", nil
}

func (l *roleProfileLeg) launchPaths(w *roleProfileClaim) []string {
	t := l.run.t
	paths := l.rolePaths(w, l.expected)
	if !l.replaces(w) {
		return paths
	}
	var replaced []string
	var err error
	if w.role == claim.RoleController {
		replaced, err = l.expected.ControllerReplacedPromptPaths(true)
	} else {
		var parts prompts.Parts
		parts, err = l.expected.ComposeReplaced(w.role)
		replaced = parts.RolePromptPaths
	}
	if err != nil {
		t.Fatalf("compose the %s's replacement: %v", w.role, err)
	}
	return append(replaced, paths[1:]...)
}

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

var roleProfilePrecedence = struct {
	below, over string
	except      []string
}{below: "the text below", over: "applies over the text above", except: []string{"task", "handoff", "`legion` operations"}}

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
		ordinary := replace.rolePaths(w, replace.expected)
		whole := w.sent(replace.composed(ordinary))
		text, err := replacedText(replace.expected, w.role)
		if err != nil {
			r.t.Fatalf("read the %s's kept prompt parts: %v", w.role, err)
		}
		if len(ordinary) > 1 {
			text += replace.composed(ordinary[1:])
		}
		kept := w.sent(strings.TrimRight(text, "\n"))
		switch {
		case strings.Contains(system, whole):
			c.failFor(w, "%s's first request holds Legion's whole %s text, which its file's `mode: replace` takes the place of", w.token, w.role)
			continue
		case w.contribution == nil || !strings.HasPrefix(w.contribution.text, kept+"\n\n"+w.contribution.repository):
			c.failFor(w, "%s's first request does not have exactly the kept %s prompt parts before its repository role file: %s",
				w.token, w.role, promptShown(kept))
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
		w.result.Prompt["replace"] = map[string]any{"sharedPartsBytes": len(kept), "wholeBytes": len(whole)}
		c.note("%s holds the parts of Legion's text its role shares (%d bytes) in place of its whole %s text (%d bytes), then its file, its task and the %d tools of the launch with no front matter",
			w.slug, len(kept), w.role, len(whole), len(first.req.toolNames()))
	}
}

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

type roleProfileSource struct{ name, text string }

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

func roleProfilePointers(sources []roleProfileSource) []string {
	var named []string
	for _, source := range sources {
		if strings.Contains(source.text, roleProfileRoleFiles) {
			named = append(named, source.name)
		}
	}
	return named
}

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
