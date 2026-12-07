package raw

import (
	"bufio"
	"bytes"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// RunRef is a head or base exactly as the run inventory records it.
type RunRef struct {
	SHA  string `json:"sha"`
	Ref  string `json:"ref"`
	Repo *struct {
		Name string `json:"name"`
		ID   int64  `json:"id"`
		URL  string `json:"url"`
	} `json:"repo,omitempty"`
}

type RunPullRequest struct {
	Number int    `json:"number"`
	Head   RunRef `json:"head"`
	Base   RunRef `json:"base"`
}

type ReferencedWorkflow struct {
	Path string `json:"path"`
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
}

type runFields struct {
	ID           *int64               `json:"id"`
	Name         *string              `json:"name"`
	Event        *string              `json:"event"`
	Path         string               `json:"path"`
	DisplayTitle string               `json:"display_title"`
	WorkflowID   int64                `json:"workflow_id"`
	CheckSuiteID int64                `json:"check_suite_id"`
	HeadBranch   *string              `json:"head_branch"`
	HeadSHA      *string              `json:"head_sha"`
	Status       *string              `json:"status"`
	Conclusion   *string              `json:"conclusion"`
	Attempt      *int                 `json:"run_attempt"`
	Created      *time.Time           `json:"created_at"`
	Started      *time.Time           `json:"run_started_at"`
	Updated      *time.Time           `json:"updated_at"`
	Pulls        []RunPullRequest     `json:"pull_requests"`
	References   []ReferencedWorkflow `json:"referenced_workflows"`
}

func (f runFields) run() (Run, error) {
	if f.ID == nil || f.Name == nil || f.Event == nil || f.HeadSHA == nil || f.Status == nil || f.Attempt == nil || f.Created == nil || f.Updated == nil {
		return Run{}, errors.New("a workflow run lacks its id, name, event, head commit, status, attempt or times")
	}
	r := Run{ID: *f.ID, Name: *f.Name, Event: *f.Event, Path: f.Path, DisplayTitle: f.DisplayTitle,
		WorkflowID: f.WorkflowID, CheckSuiteID: f.CheckSuiteID, HeadSHA: *f.HeadSHA, HeadBranch: deref(f.HeadBranch),
		Status: *f.Status, Conclusion: deref(f.Conclusion), Attempt: *f.Attempt, Created: f.Created.UTC(), Updated: f.Updated.UTC(),
		PullRequestRefs: f.Pulls, ReferencedWorkflows: f.References}
	if f.Started != nil {
		r.Started = f.Started.UTC()
	}
	if f.Pulls != nil {
		r.PullRequests = make([]int, 0, len(f.Pulls))
	}
	for _, p := range f.Pulls {
		r.PullRequests = append(r.PullRequests, p.Number)
	}
	if r.ID < 1 || r.Attempt < 1 || !IsCommitSHA(r.HeadSHA) {
		return Run{}, errors.New("a workflow run has an invalid id, attempt or head commit")
	}
	if r.Event == "merge_group" {
		match := queueBranch.FindStringSubmatch(r.HeadBranch)
		if match == nil {
			return Run{}, fmt.Errorf("the merge group's run %d has the head branch %q, which names no group", r.ID, r.HeadBranch)
		}
		n, err := strconv.Atoi(match[2])
		if err != nil {
			return Run{}, err
		}
		r.Group = &QueueGroup{Base: match[1], PullRequest: n, BaseSHA: match[3]}
	}
	return r, nil
}

// ParseRun reads the single-run route without inventing an attempt start for a pending run.
func ParseRun(body []byte) (Run, error) {
	var f runFields
	if err := json.Unmarshal(body, &f); err != nil {
		return Run{}, err
	}
	return f.run()
}

// Job and Step retain the inventory's timestamps, including missing step timing and
// started_at values on jobs that never acquired a runner.
type Job struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	RunID       int64      `json:"run_id"`
	Attempt     int        `json:"run_attempt"`
	Created     *time.Time `json:"created_at"`
	Started     *time.Time `json:"started_at"`
	Completed   *time.Time `json:"completed_at"`
	Status      string     `json:"status"`
	Conclusion  *string    `json:"conclusion"`
	RunnerID    *int64     `json:"runner_id"`
	RunnerName  *string    `json:"runner_name"`
	Labels      []string   `json:"labels"`
	CheckRunURL string     `json:"check_run_url"`
	Steps       []Step     `json:"steps"`
}

type Step struct {
	Number     int        `json:"number"`
	Name       string     `json:"name"`
	Status     string     `json:"status"`
	Conclusion *string    `json:"conclusion"`
	Started    *time.Time `json:"started_at"`
	Completed  *time.Time `json:"completed_at"`
}

func (j Job) Ran() bool {
	runner := j.RunnerName != nil && *j.RunnerName != "" || j.RunnerID != nil && *j.RunnerID != 0
	return runner && len(j.Steps) > 0
}

// Timed is false rather than a guessed duration where either bound is missing.
func (s Step) Timed() bool {
	return s.Started != nil && s.Completed != nil && !s.Completed.Before(*s.Started)
}

func ParseJobs(body []byte) (int, []Job, error) {
	var f struct {
		Total *int  `json:"total_count"`
		Jobs  []Job `json:"jobs"`
	}
	if err := json.Unmarshal(body, &f); err != nil {
		return 0, nil, err
	}
	if f.Total == nil || f.Jobs == nil {
		return 0, nil, errors.New("a jobs page lacks total_count or jobs")
	}
	for _, j := range f.Jobs {
		if j.ID < 1 || j.RunID < 1 || j.Attempt < 1 || j.Name == "" || j.Status == "" {
			return 0, nil, errors.New("a job lacks its identity, attempt, name or status")
		}
	}
	return *f.Total, f.Jobs, nil
}

type Activity struct {
	ID     int64     `json:"id"`
	Before string    `json:"before"`
	After  string    `json:"after"`
	Ref    string    `json:"ref"`
	At     time.Time `json:"timestamp"`
	Type   string    `json:"activity_type"`
	// SourceRepository is supplied by the raw file's route identity, not by GitHub.
	SourceRepository string `json:"source_repository,omitempty"`
}

// MovesTip deliberately does not enumerate activity types. An unfamiliar transition
// still moves a matching ref; an unchanged metadata event does not.
func (a Activity) MovesTip(ref string) bool { return a.Ref == ref && a.Before != a.After }

func ParseActivity(body []byte) ([]Activity, error) {
	var entries []Activity
	if err := json.Unmarshal(body, &entries); err != nil {
		return nil, err
	}
	if entries == nil {
		return nil, errors.New("activity is not an array")
	}
	for _, a := range entries {
		if a.Ref == "" || a.Type == "" || a.At.IsZero() || !IsCommitSHA(a.Before) || !IsCommitSHA(a.After) {
			return nil, errors.New("an activity entry lacks its ref, type, timestamp or before/after commits")
		}
	}
	return entries, nil
}

type CheckRun struct {
	ID         int64      `json:"id"`
	Name       string     `json:"name"`
	HeadSHA    string     `json:"head_sha"`
	Status     string     `json:"status"`
	ExternalID *string    `json:"external_id"`
	DetailsURL *string    `json:"details_url"`
	Conclusion *string    `json:"conclusion"`
	Started    *time.Time `json:"started_at"`
	Completed  *time.Time `json:"completed_at"`
	App        struct {
		ID   int64  `json:"id"`
		Slug string `json:"slug"`
	} `json:"app"`
}

func ParseCheckRuns(body []byte) (int, []CheckRun, error) {
	var f struct {
		Total  *int       `json:"total_count"`
		Checks []CheckRun `json:"check_runs"`
	}
	if err := json.Unmarshal(body, &f); err != nil {
		return 0, nil, err
	}
	if f.Total == nil || f.Checks == nil {
		return 0, nil, errors.New("a check-runs page lacks total_count or check_runs")
	}
	for _, c := range f.Checks {
		if c.ID < 1 || c.Name == "" || c.App.ID < 1 || c.App.Slug == "" {
			return 0, nil, errors.New("a check run lacks its identity, name or App identity")
		}
	}
	return *f.Total, f.Checks, nil
}

type CommitAuthor struct {
	Login string `json:"login"`
	ID    int64  `json:"id"`
	Type  string `json:"type"`
}

type PullCommit struct {
	SHA    string        `json:"sha"`
	Author *CommitAuthor `json:"author"`
	Commit struct {
		Verification struct {
			Verified   *bool      `json:"verified"`
			Reason     string     `json:"reason"`
			VerifiedAt *time.Time `json:"verified_at"`
		} `json:"verification"`
	} `json:"commit"`
}

func ParsePullCommits(body []byte) ([]PullCommit, error) {
	var commits []PullCommit
	if err := json.Unmarshal(body, &commits); err != nil {
		return nil, err
	}
	if commits == nil {
		return nil, errors.New("pull request commits are not an array")
	}
	for _, c := range commits {
		if !IsCommitSHA(c.SHA) {
			return nil, errors.New("a pull request commit has no whole sha")
		}
	}
	return commits, nil
}

type Workflow struct {
	ID    int64  `json:"id"`
	Name  string `json:"name"`
	Path  string `json:"path"`
	State string `json:"state"`
}

func ParseWorkflows(body []byte) (int, []Workflow, error) {
	var f struct {
		Total     *int       `json:"total_count"`
		Workflows []Workflow `json:"workflows"`
	}
	if err := json.Unmarshal(body, &f); err != nil {
		return 0, nil, err
	}
	if f.Total == nil || f.Workflows == nil {
		return 0, nil, errors.New("a workflow page lacks total_count or workflows")
	}
	for _, w := range f.Workflows {
		if w.ID < 1 || w.Path == "" {
			return 0, nil, errors.New("a workflow lacks its id or path")
		}
	}
	return *f.Total, f.Workflows, nil
}

type Permission struct {
	Permission string       `json:"permission"`
	RoleName   string       `json:"role_name"`
	User       CommitAuthor `json:"user"`
}

type PermissionRead struct {
	ReadAt time.Time `json:"read_at"`
	Permission
}

func ParsePermission(body []byte) (Permission, error) {
	var p Permission
	if err := json.Unmarshal(body, &p); err != nil {
		return Permission{}, err
	}
	if p.Permission == "" || p.User.Login == "" {
		return Permission{}, errors.New("a permission read lacks its permission or user")
	}
	return p, nil
}

// CheckoutLog is the only persisted part of a job log. Digest hashes the original
// response, not the filtered text. A missing log has no digest and an explicit reason.
type CheckoutLog struct {
	JobID       int64     `json:"job_id"`
	ReadAt      time.Time `json:"read_at"`
	Digest      string    `json:"digest"`
	Lines       []string  `json:"lines"`
	Unavailable string    `json:"unavailable,omitempty"`
}

var checkoutFetch = regexp.MustCompile(`(?:^|\s)(?:\S*/)?git\s+.*fetch\s+.*origin\s+\+?[0-9a-f]{40}:refs/(?:remotes/pull/[0-9]+/merge|remotes/origin/[^ ]+|heads/[^ ]+)`)
var checkoutMerge = regexp.MustCompile(`HEAD is now at [0-9a-f]+ Merge [0-9a-f]+ into [0-9a-f]+`)
var loggedCommit = regexp.MustCompile(`(?:^|\s)([0-9a-f]{40})\s*$`)

func FilterCheckoutLog(jobID int64, readAt time.Time, source io.Reader) (CheckoutLog, error) {
	out := CheckoutLog{JobID: jobID, ReadAt: readAt.UTC(), Lines: []string{}}
	afterLog := false
	digest, err := scanLog(source, func(_ int, line string) {
		if checkoutFetch.MatchString(line) || checkoutMerge.MatchString(line) || afterLog && loggedCommit.MatchString(line) {
			out.Lines = append(out.Lines, line)
		}
		afterLog = strings.Contains(line, "git log -1 --format=%H") || strings.Contains(line, "/git log -1 --format=%H")
	})
	if err != nil {
		return CheckoutLog{}, err
	}
	out.Digest = digest
	return out, nil
}

// scanLog is the one reader of a job log GitHub answered: it hands keep each line with its
// one-based number in the log, and answers the sha256 of the whole log as GitHub served it, which
// each record kept of the log names as its original's digest.
func scanLog(source io.Reader, keep func(number int, line string)) (string, error) {
	digest := sha256.New()
	scanner := bufio.NewScanner(io.TeeReader(source, digest))
	scanner.Buffer(make([]byte, 64<<10), 4<<20)
	for number := 1; scanner.Scan(); number++ {
		keep(number, scanner.Text())
	}
	if err := scanner.Err(); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// SourceFile preserves one immutable file, or the reason neither local git nor a
// GET could read it. No provenance status is inferred from a file being present.
type SourceFile struct {
	Repository  string    `json:"repository"`
	Revision    string    `json:"revision"`
	Path        string    `json:"path"`
	BlobSHA     string    `json:"blob_sha"`
	Content     *string   `json:"content"`
	Source      string    `json:"source"`
	ReadAt      time.Time `json:"read_at"`
	Unavailable string    `json:"unavailable,omitempty"`
}

func BlobSHA(content []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %d\x00", len(content))
	_, _ = h.Write(content)
	return hex.EncodeToString(h.Sum(nil))
}

// ParseSourceFile decodes one persisted source file strictly and validates it.
func ParseSourceFile(body []byte) (SourceFile, error) {
	var f SourceFile
	if err := decodeStrict(body, &f); err != nil {
		return SourceFile{}, err
	}
	if err := f.Validate(); err != nil {
		return SourceFile{}, err
	}
	return f, nil
}

// Validate holds a source file, decoded or built in memory, to its identity and to
// its bytes: an unreadable file names its reason and no blob, and a readable one's
// blob is git's hash of its content.
func (f SourceFile) Validate() error {
	if !IsRepositoryName(f.Repository) || !IsCommitSHA(f.Revision) || f.Path == "" || f.Source == "" || f.ReadAt.IsZero() {
		return errors.New("a source file lacks its repository, revision, path, source or read time")
	}
	if f.Content == nil {
		if f.Unavailable == "" || f.BlobSHA != "" {
			return errors.New("an unreadable file lacks its reason or invents a blob")
		}
	} else if f.BlobSHA != BlobSHA([]byte(*f.Content)) || f.Unavailable != "" {
		return errors.New("a source file's blob does not match its bytes")
	}
	return nil
}

func ParseCheckoutLog(body []byte) (CheckoutLog, error) {
	var log CheckoutLog
	if err := decodeStrict(body, &log); err != nil {
		return CheckoutLog{}, err
	}
	if log.JobID < 1 || log.ReadAt.IsZero() || log.Lines == nil {
		return CheckoutLog{}, errors.New("a checkout record lacks its job, time or lines")
	}
	if log.Unavailable != "" {
		if log.Digest != "" || len(log.Lines) != 0 {
			return CheckoutLog{}, errors.New("an unavailable log invents evidence")
		}
	} else if len(log.Digest) != sha256.Size*2 {
		return CheckoutLog{}, errors.New("a checkout record lacks its original log digest")
	}
	return log, nil
}

// ParsePermissionRead reads the persisted envelope, not GitHub's response.
func ParsePermissionRead(body []byte) (PermissionRead, error) {
	var p PermissionRead
	if err := decodeStrict(body, &p); err != nil {
		return PermissionRead{}, err
	}
	if p.ReadAt.IsZero() || p.User.Login == "" || p.Permission.Permission == "" {
		return PermissionRead{}, errors.New("a permission record lacks its time, user or permission")
	}
	return p, nil
}

// ParseContents reads the raw contents route. Its blob identity is git's hash of
// the served bytes, including their trailing newline.
func ParseContents(body []byte) (string, string) { return string(body), BlobSHA(body) }

// CompactPage keeps one response on one line without changing its JSON value.
func CompactPage(body []byte) ([]byte, error) {
	var out bytes.Buffer
	if err := json.Compact(&out, body); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
