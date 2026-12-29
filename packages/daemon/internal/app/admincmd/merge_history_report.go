package admincmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/spf13/cobra"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/clicmd"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/daemon"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func newMergeHistoryReportCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "merge-history-report",
		Short: clicmd.MergeHistoryReportShort,
		Args:  clicmd.ConfigOnly,
	}
	configPath := cmd.Flags().String("config", clicmd.DefaultConfigPath, "path to legion.yaml, whose postgres_dsn names the database to read")
	project := cmd.Flags().String("project", "", "the project whose recorded issues to count (default: the file's project)")
	repos := cmd.Flags().StringArray("repo", nil, "count only the issues on this repository, compared without case (repeat it for each, or give none for every repository)")
	candidates := mergeCandidateFlags{}
	cmd.Flags().BoolVar(&candidates.read, "read-candidates", false, "also read the merge candidates of each PARTIAL and NONE issue, as the daemon's merge read does, applying nothing")
	cmd.Flags().StringVar(&candidates.progress, "progress", "", "the private file the candidate reads save their progress in, and resume from (required with --read-candidates)")
	cmd.Flags().StringVar(&candidates.githubAPI, "github-api", "", "GitHub's REST root the candidate reads ask (default: https://api.github.com)")
	cmd.Flags().IntVar(&candidates.maxGets, "max-gets", 0, "the most GET attempts this run's candidate reads make, at most one pass's eight (default: eight); a count is one attempt, and a links read against a Dispatch that does not serve the issue row read sends up to three GETs for that one attempt")
	cmd.RunE = clicmd.Runs(func(ctx context.Context, _ []string) int {
		return runMergeHistoryReport(ctx, *configPath, *project, *repos, candidates, stdout, stderr)
	})
	return cmd
}

type mergeCandidateFlags struct {
	read      bool
	progress  string
	githubAPI string
	maxGets   int
}

func runMergeHistoryReport(ctx context.Context, configPath, project string, repos []string, candidates mergeCandidateFlags, stdout, stderr io.Writer) int {
	const name = "legion merge-history-report"
	report := mergeHistoryReport{Project: project, Repos: repos}
	fail := func(reason string, err error) int {
		if err != nil {
			redact.PrintRefusal(stderr, name, err)
		}
		report.Unknown = reason
		report.write(stdout)
		return 1
	}
	if candidates.read && candidates.progress == "" {
		return fail("config", errors.New("--read-candidates needs --progress, the private file its reads resume from"))
	}
	if candidates.read && candidates.githubAPI != "" {
		if err := checkGitHubAPIRoot(candidates.githubAPI); err != nil {
			return fail("config", err)
		}
	}
	cfg, err := config.LoadForLookup(configPath, nil)
	if err != nil {
		return fail("config", err)
	}
	if report.Project == "" {
		report.Project = cfg.Project
	}
	st, err := openMergeHistoryStore(ctx, cfg.PostgresDSN, cfg.Project)
	if err != nil {
		return fail("connect", err)
	}
	defer st.Close()
	var (
		at   time.Time
		rows []record.MergeHistoryRow
	)
	if err := store.TransactWith(ctx, st.Pool(), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly},
		func(ctx context.Context, tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, "select now()").Scan(&at); err != nil {
				return fmt.Errorf("read the snapshot's time: %w", err)
			}
			var err error
			rows, err = record.NewStore().MergeHistoryRows(ctx, tx, report.Project, repos)
			return err
		}); err != nil {
		return fail("read", err)
	}
	report.SnapshotAt = at
	if len(rows) == 0 {
		return fail("empty", nil)
	}
	report.Rows = rows
	report.write(stdout)
	if !candidates.read {
		return 0
	}
	read, err := readMergeCandidates(ctx, cfg, report.Project, repos, st.Pool(), rows, candidates)
	if err != nil {
		redact.PrintRefusal(stderr, name, err)
		read.Unknown = true
	}
	read.write(stdout)
	if read.Unknown {
		return 1
	}
	return 0
}

func openMergeHistoryStore(ctx context.Context, dsn, project string) (*store.Store, error) {
	return store.OpenGated(ctx, dsn, pg.Gate{Project: project}, nil)
}

func readMergeCandidates(ctx context.Context, cfg config.Config, project string, repos []string, pool *store.Pool, rows []record.MergeHistoryRow, flags mergeCandidateFlags) (mergeCandidateReport, error) {
	report := mergeCandidateReport{}
	for _, row := range rows {
		if row.Class != record.MergeHistoryAnswered {
			report.issues = append(report.issues, daemon.CensusIssue{Key: row.Key, Repo: row.Repo, Class: row.Class,
				Evidence: row.Evidence})
		}
	}
	apps := cfg.GitHubApps
	if apps.Implement.AppID != "" {
		var err error
		apps, err = config.ResolveGitHubApps(apps)
		if err != nil {
			return report, err
		}
	}
	if cfg.DispatchURL == "" || cfg.DispatchTokenFile == "" {
		return report, errors.New("--read-candidates reads Dispatch with dispatch_url and dispatch_token_file, and the file names neither or not both")
	}
	token, err := config.ReadSecretPointer("dispatch_token_file", cfg.DispatchTokenFile)
	if err != nil {
		return report, err
	}
	header, err := censusHeaderOf(cfg.PostgresDSN, project, repos)
	if err != nil {
		return report, err
	}
	progress, err := loadCensusProgress(flags.progress, header)
	if err != nil {
		return report, err
	}
	read := daemon.CensusRead{
		Dispatch:  dispatch.New(cfg.DispatchURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)),
		Tokens:    appauth.New(apps, appauth.Options{BaseURL: flags.githubAPI}),
		GitHubAPI: flags.githubAPI,
		Pool:      pool,
		Now:       mergeHistoryNow,
		MaxGets:   flags.maxGets,
		Save: func(progress daemon.CensusProgress) error {
			return saveCensusProgress(flags.progress, header, progress)
		},
	}
	progress, outcomes, err := daemon.ReadMergeCandidates(ctx, read, report.issues, progress)
	report.progress, report.outcomes = progress, outcomes
	return report, err
}

var mergeHistoryNow = time.Now

type censusHeader struct {
	Project string   `json:"project"`
	DBHost  string   `json:"dbHost"`
	DBPort  string   `json:"dbPort"`
	DBName  string   `json:"dbName"`
	Repos   []string `json:"repos"`
}

const censusProgressVersion = 1

type censusProgressFile struct {
	Version  int                   `json:"version"`
	Header   censusHeader          `json:"header"`
	Progress daemon.CensusProgress `json:"progress"`
}

func censusHeaderOf(dsn, project string, repos []string) (censusHeader, error) {
	parsed, err := pgx.ParseConfig(dsn)
	if err != nil {
		return censusHeader{}, errors.New("read the database the progress file is read against: the DSN does not parse")
	}
	lowered := make([]string, len(repos))
	for i, repo := range repos {
		lowered[i] = strings.ToLower(repo)
	}
	sort.Strings(lowered)
	return censusHeader{Project: project, DBHost: parsed.Host, DBPort: strconv.Itoa(int(parsed.Port)),
		DBName: parsed.Database, Repos: lowered}, nil
}

func (h censusHeader) diff(other censusHeader) string {
	var diffs []string
	add := func(name, want, got string) {
		if want != got {
			diffs = append(diffs, fmt.Sprintf("%s is %q, the file's is %q", name, want, got))
		}
	}
	add("project", h.Project, other.Project)
	add("database host", h.DBHost, other.DBHost)
	add("database port", h.DBPort, other.DBPort)
	add("database name", h.DBName, other.DBName)
	add("repositories", strings.Join(h.Repos, ","), strings.Join(other.Repos, ","))
	return strings.Join(diffs, "; ")
}

func loadCensusProgress(path string, want censusHeader) (daemon.CensusProgress, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return daemon.CensusProgress{}, nil
	}
	if err != nil {
		return daemon.CensusProgress{}, fmt.Errorf("read the census's progress file %s: %w", path, err)
	}
	var file censusProgressFile
	if err := json.Unmarshal(data, &file); err != nil {
		return daemon.CensusProgress{}, fmt.Errorf("decode the census's progress file %s: %w", path, err)
	}
	if names := want.diff(file.Header); names != "" {
		return daemon.CensusProgress{}, fmt.Errorf("the census's progress file %s belongs to another run: %s; resume it with the run it names, or start a new file", path, names)
	}
	switch file.Version {
	case censusProgressVersion:
	case 0:
		for key, progress := range file.Progress.Issues {
			reopened := false
			for i := range progress.Candidates {
				candidate := &progress.Candidates[i]
				if candidate.Answer != nil && candidate.Answer.Merged && !candidate.Answer.Names {
					candidate.Answer = nil
					reopened = true
				}
			}
			if reopened {
				progress.State, progress.Failures, progress.Cause, progress.RetryAt = "", 0, "", time.Time{}
				file.Progress.Issues[key] = progress
			}
		}
	default:
		return daemon.CensusProgress{}, nil
	}
	return file.Progress, nil
}

func saveCensusProgress(path string, header censusHeader, progress daemon.CensusProgress) error {
	data, err := json.Marshal(censusProgressFile{Version: censusProgressVersion, Header: header, Progress: progress})
	if err != nil {
		return err
	}
	next, err := os.CreateTemp(filepath.Dir(path), ".census-progress-*")
	if err != nil {
		return fmt.Errorf("save the census's progress: %w", err)
	}
	if _, err := next.Write(data); err != nil {
		next.Close()
		os.Remove(next.Name())
		return fmt.Errorf("save the census's progress: %w", err)
	}
	if err := next.Close(); err != nil {
		os.Remove(next.Name())
		return fmt.Errorf("save the census's progress: %w", err)
	}
	if err := os.Rename(next.Name(), path); err != nil {
		os.Remove(next.Name())
		return fmt.Errorf("save the census's progress: %w", err)
	}
	return nil
}

func checkGitHubAPIRoot(root string) error {
	parsed, err := url.Parse(root)
	if err != nil {
		return fmt.Errorf("--github-api %q is no URL: %w", root, err)
	}
	if parsed.Scheme == "https" || config.ProxylessLoopback(parsed.Hostname()) {
		return nil
	}
	return fmt.Errorf("--github-api must be an https root, except on a loopback host; its scheme is %q", parsed.Scheme)
}

type mergeCandidateReport struct {
	issues   []daemon.CensusIssue
	progress daemon.CensusProgress
	outcomes map[string]daemon.CensusOutcome
	Unknown  bool
}

func (r mergeCandidateReport) write(w io.Writer) {
	type tally struct{ candidates, answering, unread, active, wait int }
	tallies := map[record.MergeHistoryClass]*tally{record.MergeHistoryPartial: {}, record.MergeHistoryNone: {}}
	var total tally
	for _, issue := range r.issues {
		outcome := r.outcomes[issue.Key]
		for _, t := range []*tally{tallies[issue.Class], &total} {
			t.candidates++
			switch {
			case outcome.Answering:
				t.answering++
			case outcome.Unread:
				t.unread++
			case outcome.Stopped:
				t.wait++
			default:
				t.active++
			}
		}
	}
	count := func(n int) string {
		if r.Unknown {
			return clicmd.UnknownCount
		}
		return strconv.Itoa(n)
	}
	line := func(label string, t tally) {
		fmt.Fprintf(w, "%s candidates %s answering %s unread %s unfinished %s unfinished_active %s unfinished_wait %s\n", label,
			count(t.candidates), count(t.answering), count(t.unread), count(t.active+t.wait), count(t.active), count(t.wait))
	}
	line("read_PARTIAL", *tallies[record.MergeHistoryPartial])
	line("read_NONE", *tallies[record.MergeHistoryNone])
	line("read_total", total)
	uncertain := 0
	for _, progress := range r.progress.Issues {
		uncertain += progress.Uncertain
	}
	gets := r.progress.Gets
	fmt.Fprintf(w, "read_cost gets %s retries %s uncertain %s passes %s passes_lower_bound %s token_requests %s dispatch_downstream UNKNOWN\n",
		count(gets), count(r.progress.Retries), count(uncertain), count(r.progress.Passes),
		count((gets+daemon.MergeReadPassGETs-1)/daemon.MergeReadPassGETs), count(r.progress.TokenRequests))
}

type mergeHistoryReport struct {
	Project    string
	Repos      []string
	SnapshotAt time.Time
	Rows       []record.MergeHistoryRow
	Unknown    string
}

type mergeHistoryTally struct {
	issues, done, requested, missingMetadata int
}

func (t *mergeHistoryTally) add(row record.MergeHistoryRow) {
	t.issues++
	if row.Phase == phase.Done {
		t.done++
	}
	if row.Requested {
		t.requested++
	}
	if row.MissingMetadata {
		t.missingMetadata++
	}
}

func (r mergeHistoryReport) write(w io.Writer) {
	repos := "all"
	if len(r.Repos) > 0 {
		repos = strings.Join(r.Repos, " ")
	}
	fmt.Fprintf(w, "project %s\nrepos %s\n", r.Project, repos)
	snapshot := clicmd.UnknownCount
	if !r.SnapshotAt.IsZero() {
		snapshot = r.SnapshotAt.UTC().Format(time.RFC3339Nano)
	}
	fmt.Fprintf(w, "snapshot_at %s\n", snapshot)
	keys := make([]string, 0, len(r.Rows))
	for _, row := range r.Rows {
		keys = append(keys, row.Key)
	}
	selected := strconv.Itoa(len(keys))
	if r.Unknown != "" && r.SnapshotAt.IsZero() {
		selected = clicmd.UnknownCount
	}
	fmt.Fprintln(w, strings.TrimSpace("selected "+selected+" "+strings.Join(keys, " ")))
	classes := map[record.MergeHistoryClass]*mergeHistoryTally{}
	var total mergeHistoryTally
	for _, class := range record.MergeHistoryClasses {
		classes[class] = &mergeHistoryTally{}
	}
	for _, row := range r.Rows {
		classes[row.Class].add(row)
		total.add(row)
	}
	line := func(label string, t mergeHistoryTally) {
		count := func(n int) string {
			if r.Unknown != "" {
				return clicmd.UnknownCount
			}
			return strconv.Itoa(n)
		}
		fmt.Fprintf(w, "%s issues %s done %s requested %s missing_metadata %s\n", label, count(t.issues), count(t.done), count(t.requested),
			count(t.missingMetadata))
	}
	for _, class := range record.MergeHistoryClasses {
		line(string(class), *classes[class])
	}
	line("total", total)
	if r.Unknown != "" {
		fmt.Fprintf(w, "unknown %s\n", r.Unknown)
	}
}
