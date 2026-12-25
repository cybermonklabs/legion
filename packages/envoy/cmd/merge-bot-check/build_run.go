package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/runner"
)

const (
	auditProject   = "theorem-agent-infra"
	auditCluster   = "theorem-multikueue"
	buildNamespace = "builds"
	buildRefPrefix = "automation/merge-bot-build/"
)

type commandRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

func execOutput(ctx context.Context, name string, args ...string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, name, args...).Output()
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", name, strings.Join(args[:min(len(args), 2)], " "), err)
	}
	return out, nil
}

func (o options) runner() commandRunner {
	if o.command != nil {
		return o.command
	}
	return execOutput
}

type buildRunID struct {
	Staging string
	N       int
	day     time.Time
}

func parseBuildRun(value string) (buildRunID, error) {
	staging, n, ok := strings.Cut(value, "/")
	id, err := uuid.Parse(staging)
	push, nerr := strconv.Atoi(n)
	if !ok || err != nil || nerr != nil || push < 1 || id.Version() != 7 || id.String() != staging {
		return buildRunID{}, errors.New("a build-service run is <staging id>/<push n>: the staging's UUIDv7 and a positive push number")
	}
	sec, nsec := id.Time().UnixTime()
	return buildRunID{Staging: staging, N: push, day: time.Unix(sec, nsec).UTC()}, nil
}

func buildRunArguments(command string, o options) error {
	if command != "build-run" && command != "group-targets" {
		return nil
	}
	if _, err := parseBuildRun(o.buildRun); err != nil {
		return err
	}
	if !strings.HasPrefix(o.objects, "gs://") {
		return errors.New("--objects must be the gs:// prefix of the Jobs' objects")
	}
	if command == "build-run" && o.principal == "" {
		return errors.New("build-run requires --principal, Dispatch's Google identity")
	}
	if given := []bool{o.cacheFirst != "", o.cacheSecond != "", o.cacheTarget != ""}; slices.Contains(given, true) && slices.Contains(given, false) {
		return errors.New("--cache-first, --cache-second and --cache-target go together")
	}
	return nil
}

type buildStaging struct {
	ID        string          `json:"id"`
	BaseSHA   string          `json:"base_sha"`
	SHA       string          `json:"sha"`
	Tree      string          `json:"tree"`
	StartedAt time.Time       `json:"started_at"`
	EndedAt   *time.Time      `json:"ended_at"`
	Verdict   string          `json:"verdict"`
	Tester    string          `json:"tester"`
	Members   []goalMember    `json:"members"`
	Pushes    []buildPush     `json:"pushes,omitempty"`
	MainRuns  []buildMainRead `json:"main_runs,omitempty"`
}

type buildPush struct {
	N     int           `json:"n"`
	Ref   string        `json:"ref"`
	Build *buildService `json:"build,omitempty"`
}

type buildMainRead struct {
	Commit string        `json:"commit"`
	Build  *buildService `json:"build"`
}

type buildService struct {
	Jobs   []buildJob   `json:"jobs"`
	Result *buildResult `json:"result"`
}

type buildJob struct {
	Name       string `json:"name"`
	Role       string `json:"role"`
	Part       int    `json:"part"`
	ManagerUID string `json:"manager_uid"`
	WorkerUID  string `json:"worker_uid"`
	End        string `json:"end"`
}

type buildResult struct {
	Outcome string            `json:"outcome"`
	Reason  string            `json:"reason,omitempty"`
	Parts   []buildResultPart `json:"parts"`
}

type buildResultPart struct {
	Job     string        `json:"job"`
	Objects []buildObject `json:"objects"`
}

type buildObject struct {
	Name       string           `json:"name"`
	Generation objectGeneration `json:"generation"`
}

type objectGeneration string

func (g *objectGeneration) UnmarshalJSON(b []byte) error {
	var text string
	if json.Unmarshal(b, &text) == nil {
		*g = objectGeneration(text)
		return nil
	}
	var n json.Number
	if err := json.Unmarshal(b, &n); err != nil {
		return fmt.Errorf("object generation %s is neither a number nor a string", b)
	}
	*g = objectGeneration(n.String())
	return nil
}

type auditCreate struct {
	Job       string    `json:"job"`
	Principal string    `json:"principal"`
	UID       string    `json:"uid"`
	Code      int       `json:"code"`
	Timestamp time.Time `json:"timestamp"`
}

type testCase struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

type buildPartRead struct {
	Job       string                `json:"job"`
	Exit      *int                  `json:"exit"`
	BaseFiles map[string]string     `json:"base_files"`
	BEP       *bepRead              `json:"bep"`
	TestXML   map[string][]testCase `json:"test_xml,omitempty"`
}

type buildEvidence struct {
	Commit string          `json:"commit,omitempty"`
	Build  *buildService   `json:"build,omitempty"`
	Audit  []auditCreate   `json:"audit"`
	Parts  []buildPartRead `json:"parts"`
}

type bepRead struct {
	Complete    bool               `json:"complete"`
	Command     string             `json:"command"`
	Commit      string             `json:"commit"`
	Base        string             `json:"base"`
	SizeFilters []string           `json:"size_filters,omitempty"`
	Options     map[string]string  `json:"options"`
	Built       []string           `json:"built"`
	Failed      map[string]string  `json:"failed,omitempty"`
	Tests       map[string]bepTest `json:"tests"`
}

type bepTest struct {
	Status string `json:"status"`
	Ran    bool   `json:"ran"`
	Cached bool   `json:"cached"`
	Remote bool   `json:"remote"`
}

type queryTarget struct {
	Label string   `json:"label"`
	Class string   `json:"class"`
	Tags  []string `json:"tags"`
}

func (t queryTarget) test() bool { return strings.HasSuffix(t.Class, "_test") }

type cachePairRead struct {
	Target string   `json:"target"`
	First  *bepRead `json:"first"`
	Second *bepRead `json:"second"`
}

type landedCommit struct {
	Commit string `json:"commit"`
	Tree   string `json:"tree"`
}

type buildRunRecord struct {
	Repo      string            `json:"repo"`
	Run       string            `json:"run"`
	Principal string            `json:"principal"`
	Staging   *buildStaging     `json:"staging"`
	Push      *buildPush        `json:"push"`
	Group     *buildEvidence    `json:"group"`
	BaseFiles map[string]string `json:"base_files"`
	Query     []queryTarget     `json:"query"`
	Cache     *cachePairRead    `json:"cache"`
	Landed    *landedCommit     `json:"landed"`
	MainRuns  []buildEvidence   `json:"main_runs"`
	Actions   []workflowRun     `json:"actions_runs"`
}

func (c *apiClient) readBuildRun(ctx context.Context, repo string, id buildRunID) (*buildStaging, *buildPush, error) {
	for day := 0; day <= 1; day++ {
		var stages struct {
			Stagings []buildStaging `json:"stagings"`
		}
		if err := c.dispatchGet(ctx, "staging", repo, id.day.AddDate(0, 0, day).Format(time.DateOnly), &stages); err != nil {
			return nil, nil, err
		}
		for _, s := range stages.Stagings {
			if s.ID != id.Staging {
				continue
			}
			i := slices.IndexFunc(s.Pushes, func(p buildPush) bool { return p.N == id.N })
			if i < 0 {
				return nil, nil, fmt.Errorf("staging %s has no push %d", id.Staging, id.N)
			}
			push := s.Pushes[i]
			s.Pushes = nil
			return &s, &push, nil
		}
	}
	return nil, nil, fmt.Errorf("no staging %s is listed on the day of its ID or the next", id.Staging)
}

type evidenceReads struct {
	audit, testXML bool
}

func readBuildEvidence(ctx context.Context, cmd commandRunner, o options, since time.Time, build *buildService, reads evidenceReads, e *buildEvidence) error {
	if reads.audit {
		names := make([]string, 0, len(build.Jobs))
		for _, job := range build.Jobs {
			names = append(names, job.Name)
		}
		rows, err := readAuditCreates(ctx, cmd, names, since)
		if err != nil {
			return err
		}
		e.Audit = rows
	}
	if build.Result == nil {
		return nil
	}
	for _, part := range build.Result.Parts {
		read := buildPartRead{Job: part.Job}
		err := readPart(ctx, cmd, o.objects, part, reads.testXML, &read)
		e.Parts = append(e.Parts, read)
		if err != nil {
			return err
		}
	}
	return nil
}

func objectURL(root, job string, object buildObject) string {
	return strings.TrimSuffix(root, "/") + "/" + job + "/" + object.Name + "#" + string(object.Generation)
}

func readPart(ctx context.Context, cmd commandRunner, root string, part buildResultPart, testXML bool, read *buildPartRead) error {
	object := func(name string) (buildObject, bool) {
		i := slices.IndexFunc(part.Objects, func(o buildObject) bool { return o.Name == name })
		if i < 0 {
			return buildObject{}, false
		}
		return part.Objects[i], true
	}
	fetch := func(o buildObject) ([]byte, error) {
		if o.Generation == "" {
			return nil, fmt.Errorf("part %s's object %s has no generation", part.Job, o.Name)
		}
		return cmd(ctx, "gcloud", "storage", "cat", objectURL(root, part.Job, o))
	}
	for _, name := range []string{"group.exit", "part.json", runner.BazelBEPFile} {
		o, ok := object(name)
		if !ok {
			return fmt.Errorf("part %s's result lists no %s", part.Job, name)
		}
		b, err := fetch(o)
		if err != nil {
			return err
		}
		switch name {
		case "group.exit":
			fields := strings.Fields(string(b))
			exit, err := strconv.Atoi(strings.Join(fields[:min(len(fields), 1)], ""))
			if err != nil {
				return fmt.Errorf("part %s's group.exit holds no Bazel exit", part.Job)
			}
			read.Exit = &exit
		case "part.json":
			var spec struct {
				BaseFiles map[string]string `json:"base_files"`
			}
			if err := json.Unmarshal(b, &spec); err != nil {
				return fmt.Errorf("part %s's part.json is not JSON", part.Job)
			}
			read.BaseFiles = spec.BaseFiles
		default:
			bep, err := readBEP(bytes.NewReader(b))
			if err != nil {
				return fmt.Errorf("part %s's bep.json: %w", part.Job, err)
			}
			read.BEP = &bep
		}
	}
	if !testXML {
		return nil
	}
	read.TestXML = map[string][]testCase{}
	labels := slices.Sorted(maps.Keys(read.BEP.Tests))
	for _, o := range part.Objects {
		label, ok := testXMLLabel(o.Name, labels)
		if !ok {
			continue
		}
		b, err := fetch(o)
		if err != nil {
			return err
		}
		cases, err := junitCases(b)
		if err != nil {
			return fmt.Errorf("part %s's %s: %w", part.Job, o.Name, err)
		}
		read.TestXML[label] = append(read.TestXML[label], cases...)
	}
	return nil
}

func readAuditCreates(ctx context.Context, cmd commandRunner, names []string, since time.Time) ([]auditCreate, error) {
	if len(names) == 0 {
		return nil, errors.New("the run names no Job")
	}
	resources := make([]string, len(names))
	for i, name := range names {
		resources[i] = strconv.Quote("batch/v1/namespaces/" + buildNamespace + "/jobs/" + name)
	}
	filter := strings.Join([]string{
		`resource.type="k8s_cluster"`,
		`resource.labels.cluster_name="` + auditCluster + `"`,
		`protoPayload.methodName="io.k8s.batch.v1.jobs.create"`,
		"protoPayload.resourceName=(" + strings.Join(resources, " OR ") + ")",
		`timestamp>="` + since.UTC().Format(time.RFC3339) + `"`,
	}, " AND ")
	out, err := cmd(ctx, "gcloud", "logging", "read", filter, "--project="+auditProject, "--format=json")
	if err != nil {
		return nil, err
	}
	var entries []struct {
		Timestamp    time.Time `json:"timestamp"`
		ProtoPayload struct {
			ResourceName       string `json:"resourceName"`
			AuthenticationInfo struct {
				PrincipalEmail string `json:"principalEmail"`
			} `json:"authenticationInfo"`
			Response struct {
				Metadata struct {
					UID string `json:"uid"`
				} `json:"metadata"`
			} `json:"response"`
			Status struct {
				Code int `json:"code"`
			} `json:"status"`
		} `json:"protoPayload"`
	}
	if err := json.Unmarshal(out, &entries); err != nil {
		return nil, errors.New("gcloud logging read: the answer is not a JSON list of log entries")
	}
	rows := make([]auditCreate, 0, len(entries))
	for _, e := range entries {
		p := e.ProtoPayload
		rows = append(rows, auditCreate{
			Job:       strings.TrimPrefix(p.ResourceName, "batch/v1/namespaces/"+buildNamespace+"/jobs/"),
			Principal: p.AuthenticationInfo.PrincipalEmail, UID: p.Response.Metadata.UID, Code: p.Status.Code, Timestamp: e.Timestamp,
		})
	}
	return rows, nil
}

func hashBaseFiles(ctx context.Context, cmd commandRunner, base string, parts []buildPartRead) (map[string]string, error) {
	dir := checkoutDir()
	if _, err := cmd(ctx, "git", "-C", dir, "cat-file", "-e", base+"^{commit}"); err != nil {
		return nil, fmt.Errorf("the base commit %s is not in the checkout %s: fetch it", base, dir)
	}
	hashes := map[string]string{}
	for _, part := range parts {
		for path := range part.BaseFiles {
			if _, done := hashes[path]; done {
				continue
			}
			b, err := cmd(ctx, "git", "-C", dir, "cat-file", "blob", base+":"+path)
			if err != nil {
				hashes[path] = ""
				continue
			}
			sum := sha256.Sum256(b)
			hashes[path] = hex.EncodeToString(sum[:])
		}
	}
	return hashes, nil
}

func readQueryFile(name string) ([]queryTarget, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, fmt.Errorf("the list of //... is unreadable: %v", err)
	}
	targets := []queryTarget{}
	for line := range strings.Lines(string(b)) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var target struct {
			Type string `json:"type"`
			Rule struct {
				Name      string `json:"name"`
				RuleClass string `json:"ruleClass"`
				Attribute []struct {
					Name            string   `json:"name"`
					StringListValue []string `json:"stringListValue"`
				} `json:"attribute"`
			} `json:"rule"`
		}
		if err := json.Unmarshal([]byte(line), &target); err != nil {
			return nil, errors.New("the list of //... is not bazel query's streamed_jsonproto output")
		}
		if target.Type != "RULE" {
			continue
		}
		t := queryTarget{Label: strings.TrimPrefix(target.Rule.Name, "@@"), Class: target.Rule.RuleClass, Tags: []string{}}
		for _, a := range target.Rule.Attribute {
			if a.Name == "tags" {
				t.Tags = append(t.Tags, a.StringListValue...)
			}
		}
		targets = append(targets, t)
	}
	return targets, nil
}

func readBEPFile(name string) (*bepRead, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, fmt.Errorf("%s is unreadable: %v", name, err)
	}
	defer func() { _ = f.Close() }()
	bep, err := readBEP(f)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return &bep, nil
}

func collectBuildRun(ctx context.Context, c *apiClient, o options, r *buildRunRecord) error {
	cmd := o.runner()
	r.Repo, r.Run, r.Principal = o.repo, o.buildRun, o.principal
	id, err := parseBuildRun(o.buildRun)
	if err != nil {
		return err
	}
	if o.queryFile != "" {
		if r.Query, err = readQueryFile(o.queryFile); err != nil {
			return err
		}
	}
	if o.cacheFirst != "" {
		r.Cache = &cachePairRead{Target: o.cacheTarget}
		if r.Cache.First, err = readBEPFile(o.cacheFirst); err != nil {
			return err
		}
		if r.Cache.Second, err = readBEPFile(o.cacheSecond); err != nil {
			return err
		}
	}
	if r.Staging, r.Push, err = c.readBuildRun(ctx, o.repo, id); err != nil {
		return err
	}
	mainRuns := r.Staging.MainRuns
	r.Staging.MainRuns = nil
	if r.Push.Build == nil {
		return fmt.Errorf("push %d of staging %s carries no build-service run", id.N, id.Staging)
	}
	r.Group = &buildEvidence{}
	if err := readBuildEvidence(ctx, cmd, o, r.Staging.StartedAt, r.Push.Build, evidenceReads{audit: true}, r.Group); err != nil {
		return err
	}
	if r.BaseFiles, err = hashBaseFiles(ctx, cmd, r.Staging.BaseSHA, r.Group.Parts); err != nil {
		return err
	}
	ref := strings.TrimPrefix(r.Push.Ref, "refs/heads/")
	if r.Actions, err = pageList[workflowRun](ctx, c, "/repos/"+o.repo+"/actions/runs?branch="+url.QueryEscape(ref), "workflow_runs"); err != nil {
		return err
	}
	if r.Actions == nil {
		r.Actions = []workflowRun{}
	}
	if r.Staging.EndedAt == nil {
		return nil
	}
	if r.Landed, err = c.landedCommit(ctx, o.repo, r.Staging); err != nil || r.Landed == nil {
		return err
	}
	for _, run := range mainRuns {
		if run.Commit != r.Landed.Commit || run.Build == nil {
			continue
		}
		e := buildEvidence{Commit: run.Commit, Build: run.Build}
		err := readBuildEvidence(ctx, cmd, o, r.Staging.StartedAt, run.Build, evidenceReads{audit: true}, &e)
		r.MainRuns = append(r.MainRuns, e)
		if err != nil {
			return err
		}
	}
	if r.MainRuns == nil {
		r.MainRuns = []buildEvidence{}
	}
	return nil
}

func (c *apiClient) landedCommit(ctx context.Context, repo string, s *buildStaging) (*landedCommit, error) {
	var last *goalJournalRow
	for day := 0; day <= 1; day++ {
		var journal goalJournalDay
		if err := c.dispatchGet(ctx, "journal", repo, s.EndedAt.UTC().AddDate(0, 0, day).Format(time.DateOnly), &journal); err != nil {
			return nil, err
		}
		for i, row := range journal.Rows {
			if row.Staging == s.ID && row.receipt() && len(row.Layers) > 0 && (last == nil || row.ConfirmedAt.After(*last.ConfirmedAt)) {
				last = &journal.Rows[i]
			}
		}
	}
	if last == nil {
		return nil, nil
	}
	landed := &landedCommit{Commit: last.Layers[len(last.Layers)-1].Commit}
	tree, err := c.tree(ctx, repo, landed.Commit)
	landed.Tree = tree
	return landed, err
}

func checkBuildRun(r *buildRunRecord, _ options) result {
	var out result
	if r.Staging == nil || r.Push == nil || r.Push.Build == nil || r.Group == nil {
		out.unread("the build-service run %s was not read", r.Run)
		return out
	}
	if r.Staging.Tester != "build" {
		out.unread("staging %s was tested by %q, not the build service", r.Staging.ID, r.Staging.Tester)
		return out
	}
	build := r.Push.Build
	out.summary = append(out.summary, fmt.Sprintf("run %s: staging commit %s on base %s, %d Jobs, %d parts", r.Run, r.Staging.SHA, r.Staging.BaseSHA, len(build.Jobs), len(r.Group.Parts)))
	checkJobsCreated(&out, "the run", r.Principal, build, r.Group.Audit)
	checkTested(&out, r)
	checkCoverage(&out, "the run", r.Query, r.Group.Parts)
	checkCachePair(&out, r.Cache)
	checkRunEnd(&out, "the run", build, r.Group.Parts)
	checkMainRun(&out, r)
	checkActions(&out, r.Push.Ref, r.Actions)
	return out
}

func checkJobsCreated(out *result, what, principal string, build *buildService, audit []auditCreate) {
	switch {
	case principal == "":
		out.unread("%s: Dispatch's principal is unnamed (--principal)", what)
		return
	case audit == nil:
		out.unread("%s: the audit rows of its Jobs were not read", what)
		return
	case len(build.Jobs) == 0:
		out.unread("%s names no Job", what)
		return
	}
	for _, job := range build.Jobs {
		rows := slices.DeleteFunc(slices.Clone(audit), func(a auditCreate) bool { return a.Job != job.Name })
		i := slices.IndexFunc(rows, func(a auditCreate) bool { return a.UID == job.ManagerUID && a.Code == 0 })
		switch {
		case job.ManagerUID == "":
			out.unread("%s: the journal holds no UID for Job %s", what, job.Name)
		case len(rows) == 0:
			out.unread("%s: no audit row names Job %s", what, job.Name)
		case i < 0:
			out.fail("%s: Job %s's audit rows create UID %s, not the UID %s that the journal holds", what, job.Name, rows[0].UID, job.ManagerUID)
		case rows[i].Principal != principal:
			out.fail("%s: Job %s (UID %s) was created by %s, not Dispatch's principal %s", what, job.Name, job.ManagerUID, rows[i].Principal, principal)
		}
	}
}

func checkTested(out *result, r *buildRunRecord) {
	s := r.Staging
	if len(r.Group.Parts) == 0 {
		out.unread("the run holds no part result")
		return
	}
	for _, part := range r.Group.Parts {
		if part.BEP == nil || !part.BEP.Complete {
			out.unread("part %s's BEP was not read whole", part.Job)
			continue
		}
		if part.BEP.Commit != s.SHA {
			out.fail("part %s's BEP names commit %q, not the staging commit %s", part.Job, part.BEP.Commit, s.SHA)
		}
		if part.BEP.Base != s.BaseSHA {
			out.fail("part %s's BEP names base %q, not the staging's base %s", part.Job, part.BEP.Base, s.BaseSHA)
		}
		if len(part.BaseFiles) == 0 {
			out.unread("part %s records no staged base file", part.Job)
			continue
		}
		for _, path := range slices.Sorted(maps.Keys(part.BaseFiles)) {
			want, hashed := r.BaseFiles[path]
			switch {
			case !hashed:
				out.unread("%s at the base commit %s was not hashed", path, s.BaseSHA)
			case want == "":
				out.fail("part %s staged %s, which the base commit %s does not hold", part.Job, path, s.BaseSHA)
			case want != part.BaseFiles[path]:
				out.fail("part %s staged %s with SHA-256 %s, but the file at the base commit %s has %s", part.Job, path, part.BaseFiles[path], s.BaseSHA, want)
			}
		}
	}
}

func checkCoverage(out *result, what string, query []queryTarget, parts []buildPartRead) {
	if len(query) == 0 {
		out.unread("%s: no list of //... at its commit was given (--query-file)", what)
		return
	}
	if len(parts) == 0 {
		out.unread("%s holds no part result", what)
		return
	}
	built, tested := map[string]bool{}, map[string]bool{}
	for _, part := range parts {
		if part.BEP == nil {
			out.unread("%s: part %s's BEP was not read", what, part.Job)
			return
		}
		for _, filter := range part.BEP.SizeFilters {
			out.fail("%s: part %s's Bazel command holds the size filter --test_size_filters=%s", what, part.Job, filter)
		}
		for _, label := range part.BEP.Built {
			built[label] = true
		}
		for label, test := range part.BEP.Tests {
			tested[label] = tested[label] || test.Status != ""
		}
	}
	for _, target := range query {
		switch {
		case target.test() && !tested[target.Label]:
			out.fail("%s: no part tested %s, a test of //...", what, target.Label)
		case !target.test() && !built[target.Label]:
			out.fail("%s: no part built %s, a target of //...", what, target.Label)
		}
	}
}

func checkCachePair(out *result, pair *cachePairRead) {
	if pair == nil || pair.Target == "" {
		out.unread("the cache arm has no planted pair (--cache-first, --cache-second, --cache-target)")
		return
	}
	first, second := pair.First, pair.Second
	if first == nil || second == nil || !first.Complete || !second.Complete {
		out.unread("the planted pair's BEPs were not read whole")
		return
	}
	if first.Commit == "" || first.Commit != second.Commit {
		out.unread("the planted pair ran commits %q and %q, not one planted commit twice", first.Commit, second.Commit)
		return
	}
	uploads, err := strconv.ParseBool(first.Options["remote_upload_local_results"])
	if first.Options["remote_cache"] == "" || err != nil || !uploads {
		out.fail("the first run of the planted pair has remote uploads off (--remote_cache=%q, --remote_upload_local_results=%q)", first.Options["remote_cache"], first.Options["remote_upload_local_results"])
	}
	a, readA := first.Tests[pair.Target]
	b, readB := second.Tests[pair.Target]
	if !readA || !readB {
		out.unread("the planted pair holds no result of %s in each run", pair.Target)
		return
	}
	if a.Cached || !a.Ran {
		out.fail("the first run of the planted pair hit the key of %s: the key was not fresh", pair.Target)
	}
	switch {
	case b.Ran:
		out.fail("the second run of the planted pair executed %s instead of taking it from the shared cache", pair.Target)
	case !b.Remote:
		out.fail("the second run of the planted pair did not take %s from the shared cache", pair.Target)
	}
}

func partsOutcome(parts []buildPartRead) (string, error) {
	if len(parts) == 0 {
		return "", errors.New("it holds no part result")
	}
	outcome := "passed"
	for _, part := range parts {
		switch {
		case part.Exit == nil:
			return "", fmt.Errorf("part %s's Bazel exit was not read", part.Job)
		case *part.Exit == 1 || *part.Exit == 3:
			outcome = "failed"
		case *part.Exit != 0:
			return "none", nil
		}
	}
	return outcome, nil
}

func checkRunEnd(out *result, what string, build *buildService, parts []buildPartRead) {
	if build.Result == nil {
		out.unread("%s: the journal holds no result", what)
		return
	}
	recorded := build.Result.Outcome
	switch recorded {
	case "none":
		return
	case "passed", "failed":
	default:
		out.unread("%s: the journal's outcome %q is none of passed, failed and none", what, recorded)
		return
	}
	for _, job := range build.Jobs {
		if job.End != "complete" {
			out.fail("%s: Dispatch read the run as %s while Job %s ended %q", what, recorded, job.Name, job.End)
		}
	}
	outcome, err := partsOutcome(parts)
	switch {
	case err != nil:
		out.unread("%s: %v", what, err)
	case outcome != recorded:
		out.fail("%s: the journal records %s, but its parts' Bazel exits give %s", what, recorded, outcome)
	}
}

func checkMainRun(out *result, r *buildRunRecord) {
	if r.Landed == nil {
		out.unread("the journal holds no confirmed merge of staging %s, so the run of main after its landing cannot be judged", r.Staging.ID)
		return
	}
	landed := r.Landed.Commit
	if r.MainRuns == nil {
		out.unread("the full runs of main at %s were not read", landed)
		return
	}
	accepted := slices.DeleteFunc(slices.Clone(r.MainRuns), func(e buildEvidence) bool {
		return e.Commit != landed || e.Build == nil || e.Build.Result == nil || e.Build.Result.Outcome == "none"
	})
	if len(accepted) == 0 {
		out.fail("the journal holds no accepted full run of %s, the commit that the group's last merge made", landed)
		return
	}
	for _, run := range accepted {
		what := "the run of main at " + landed
		checkJobsCreated(out, what, r.Principal, run.Build, run.Audit)
		if r.Landed.Tree == "" || r.Landed.Tree != r.Staging.Tree {
			out.unread("%s: its tree %q is not the staging's tree %s, so the list of //... is not its", what, r.Landed.Tree, r.Staging.Tree)
		} else {
			checkCoverage(out, what, r.Query, run.Parts)
		}
		checkRunEnd(out, what, run.Build, run.Parts)
	}
}

func checkActions(out *result, ref string, runs []workflowRun) {
	ref = strings.TrimPrefix(ref, "refs/heads/")
	switch {
	case !strings.HasPrefix(ref, buildRefPrefix):
		out.unread("the run's ref %q is not a ref of the build-service tester (%s)", ref, buildRefPrefix)
	case runs == nil:
		out.unread("GitHub Actions runs on %s were not read", ref)
	}
	for _, run := range runs {
		out.fail("GitHub Actions run %d (%s) ran on %s, a ref of the build-service tester", run.ID, run.Path, ref)
	}
}

type bepEvent struct {
	runner.BazelBEPFrame
	ID struct {
		Summary    *struct{ Label string }         `json:"testSummary"`
		Result     *struct{ Label string }         `json:"testResult"`
		Completed  *struct{ Label, Aspect string } `json:"targetCompleted"`
		Configured *struct{ Label string }         `json:"targetConfigured"`
	} `json:"id"`
	Summary *struct {
		OverallStatus string `json:"overallStatus"`
	} `json:"testSummary"`
	Result *struct {
		CachedLocally bool `json:"cachedLocally"`
		ExecutionInfo struct {
			CachedRemotely bool `json:"cachedRemotely"`
		} `json:"executionInfo"`
	} `json:"testResult"`
	Completed *struct {
		Success       bool `json:"success"`
		FailureDetail *struct {
			Message string `json:"message"`
		} `json:"failureDetail"`
	} `json:"completed"`
	Aborted *struct {
		Reason      string `json:"reason"`
		Description string `json:"description"`
	} `json:"aborted"`
	BuildMetadata *struct {
		Metadata map[string]string `json:"metadata"`
	} `json:"buildMetadata"`
	CommandLine *runner.BazelCommandLine `json:"structuredCommandLine"`
}

func (e *bepEvent) label() string {
	switch id := e.ID; {
	case id.Summary != nil:
		return id.Summary.Label
	case id.Result != nil:
		return id.Result.Label
	case id.Completed != nil && id.Completed.Aspect == "":
		return id.Completed.Label
	case id.Configured != nil:
		return id.Configured.Label
	}
	return ""
}

func (bep *bepRead) commandLine(line *runner.BazelCommandLine) error {
	if line == nil || line.Label != "canonical" {
		return nil
	}
	for _, section := range line.Sections {
		if section.Label != "command options" {
			continue
		}
		for _, option := range section.Options.Options {
			switch option.Name {
			case "test_size_filters":
				if option.Value != "" {
					bep.SizeFilters = append(bep.SizeFilters, option.Value)
				}
			case "repo_env":
				if base, ok := strings.CutPrefix(option.Value, "LEGION_BASE_SHA="); ok {
					bep.Base = base
				}
			case "remote_cache":
				endpoint, err := recordedCacheEndpoint(option.Value)
				if err != nil {
					return err
				}
				bep.Options[option.Name] = endpoint
			case "remote_upload_local_results":
				bep.Options[option.Name] = option.Value
			}
		}
	}
	return nil
}

func readBEP(r io.Reader) (bepRead, error) {
	bep := bepRead{Options: map[string]string{}, Built: []string{}, Failed: map[string]string{}, Tests: map[string]bepTest{}}
	built := map[string]bool{}
	run, err := runner.ScanBazelBEP[bepEvent](r, func(e *bepEvent) error {
		if e.BuildMetadata != nil {
			bep.Commit = e.BuildMetadata.Metadata["COMMIT_SHA"]
		}
		if err := bep.commandLine(e.CommandLine); err != nil {
			return err
		}
		label := strings.TrimPrefix(e.label(), "@@")
		if label == "" {
			return nil
		}
		test := bep.Tests[label]
		switch {
		case e.Aborted != nil:
			bep.Failed[label] = strings.TrimSpace(e.Aborted.Reason + ": " + e.Aborted.Description)
		case e.ID.Summary != nil && e.Summary != nil:
			if test.Status == "" || test.Status == "PASSED" {
				test.Status = e.Summary.OverallStatus
			}
			bep.Tests[label] = test
		case e.ID.Result != nil && e.Result != nil:
			remote := e.Result.ExecutionInfo.CachedRemotely
			cached := remote || e.Result.CachedLocally
			test.Cached, test.Ran, test.Remote = test.Cached || cached, test.Ran || !cached, test.Remote || remote
			bep.Tests[label] = test
		case e.ID.Completed != nil && e.Completed != nil && e.Completed.Success:
			built[label] = true
		case e.ID.Completed != nil && e.Completed != nil:
			failure := "not built"
			if detail := e.Completed.FailureDetail; detail != nil && detail.Message != "" {
				failure = detail.Message
			}
			bep.Failed[label] = failure
		}
		return nil
	})
	if err != nil {
		return bep, err
	}
	bep.Complete, bep.Command, bep.Built = run.Complete, run.Command, slices.Sorted(maps.Keys(built))
	return bep, nil
}
