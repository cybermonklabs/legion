package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

type millis int64

func stampOf(t time.Time) millis { return millis(t.UnixMilli()) }

func (m millis) time() time.Time { return time.UnixMilli(int64(m)).UTC() }

func (m millis) MarshalJSON() ([]byte, error) { return json.Marshal(m.time().Format(millisLayout)) }

func (m *millis) UnmarshalJSON(text []byte) error {
	var stamp string
	if err := json.Unmarshal(text, &stamp); err != nil {
		return err
	}
	at, err := time.Parse(millisLayout, stamp)
	*m = stampOf(at)
	return err
}

type coverageDeclaration struct {
	Side  string  `json:"side"`
	Kind  string  `json:"kind"`
	Name  *string `json:"name"`
	Count uint32  `json:"count"`
}

type coverageFile struct {
	OldPath      string                `json:"old_path"`
	NewPath      string                `json:"new_path"`
	Status       string                `json:"status"`
	Before       *uint32               `json:"before_count"`
	After        *uint32               `json:"after_count"`
	Complete     uint8                 `json:"complete"`
	Declarations []coverageDeclaration `json:"declarations"`
	Reason       string                `json:"reason"`
}

type proofResult struct {
	Evidence string         `json:"evidence"`
	Files    []coverageFile `json:"files"`
}

type sourceRow struct {
	proofResult
	Repo         string  `json:"repo"`
	SHA          string  `json:"sha"`
	RepositoryID *uint64 `json:"repository_id"`
	FirstParent  string  `json:"first_parent"`
	RunAt        millis  `json:"run_at"`
}

type proofRead struct {
	payload, rows []sourceRow
}

type coverageFactRow struct {
	Project      string         `json:"project"`
	RepositoryID uint64         `json:"repository_id"`
	Ref          string         `json:"ref"`
	SHA          string         `json:"sha"`
	FactID       string         `json:"fact_id"`
	Version      string         `json:"version"`
	Kind         string         `json:"kind"`
	Boundary     string         `json:"boundary"`
	FirstParent  string         `json:"first_parent"`
	PRState      string         `json:"pr_state"`
	PR           *uint64        `json:"pr"`
	MergedAt     *millis        `json:"merged_at"`
	CommittedAt  *millis        `json:"committed_at"`
	ProofRule    string         `json:"proof_rule"`
	SourceRunAt  *millis        `json:"source_run_at"`
	Evidence     string         `json:"evidence"`
	Files        []coverageFile `json:"files"`
}

type storedFact struct {
	coverageFactRow
	Content string `json:"content"`
}

type namedFact struct {
	FactID  string `json:"fact_id"`
	Content string `json:"content"`
	Version string `json:"version"`
}

type coverageInterval struct {
	RegistrationVersion uint32  `json:"registration_version"`
	RepositoryID        *uint64 `json:"repository_id"`
	Ref                 string  `json:"ref"`
	Anchor              string  `json:"walk_from_exclusive"`
	Tip                 string  `json:"tip_inclusive"`
	From                millis  `json:"covered_from"`
	Until               millis  `json:"covered_until"`
	ExtendedAt          *millis `json:"extended_at"`
	State               string  `json:"state"`
	Reason              string  `json:"reason"`
}

type publicationRow struct {
	Project             string             `json:"project"`
	Repo                string             `json:"repo"`
	Seq                 uint64             `json:"seq"`
	Phase               string             `json:"phase"`
	Version             string             `json:"version"`
	BaseVersion         string             `json:"base_version"`
	RunAt               millis             `json:"run_at"`
	RegistrationVersion uint32             `json:"registration_version"`
	RepositoryID        *uint64            `json:"repository_id"`
	Ref                 string             `json:"ref"`
	Facts               []namedFact        `json:"facts"`
	Segments            []coverageInterval `json:"segments"`
}

type basePublication struct {
	publicationRow
	fault string
	facts []storedFact
}

type publicationReceipt struct {
	Repo        string `json:"repo"`
	Seq         uint64 `json:"seq"`
	Phase       string `json:"phase"`
	Version     string `json:"version"`
	BaseVersion string `json:"base_version"`
	Ref         string `json:"ref"`
}

type publishedResult struct {
	SHA         string `json:"sha"`
	RunAt       millis `json:"source_run_at"`
	FirstParent string `json:"first_parent"`
	ProofRule   string `json:"proof_rule"`
	proofResult
	Tied uint8 `json:"tied"`
}

type registration struct {
	Version     uint32   `json:"version"`
	Project     string   `json:"project"`
	Repository  string   `json:"repository"`
	FormerNames []string `json:"former_names"`
	Start       millis   `json:"start_at"`
}

type repositoryName struct {
	RepositoryID uint64 `json:"repository_id"`
	Project      string `json:"project"`
}

type storedClose struct {
	Number   uint64 `json:"number"`
	SHA      string `json:"merge_commit_sha"`
	Branch   string `json:"base_ref"`
	Merged   uint8  `json:"has_merged_at"`
	MergedAt millis `json:"at"`
}

type coverageStream struct {
	Project string `json:"project"`
	Repo    string `json:"repo"`
}

type coverageStore interface {
	open(ctx context.Context) error
	registrations(ctx context.Context) ([]registration, error)
	streams(ctx context.Context) ([]coverageStream, error)
	base(ctx context.Context, stream coverageStream) (*basePublication, error)
	namedElsewhere(ctx context.Context, project string, repositoryIDs []uint64) (bool, error)
	closes(ctx context.Context, repositoryID uint64, branch string) ([]storedClose, error)
	proofs(ctx context.Context, names []string) ([]proofRead, error)
	remember(ctx context.Context, conflicts []coverageFactRow) error
	latest(ctx context.Context, project string, repositoryID uint64) ([]publishedResult, error)
	publish(ctx context.Context, row publicationRow, former *basePublication, fresh []coverageFactRow, kept []storedFact) error
}

type replicatedCoverageStore struct {
	replicas      []replicaClient
	members       map[string]string
	quorumTimeout time.Duration
	settleFor     time.Duration
	pause         time.Duration
}

func newCoverageStore(replicas []replicaClient) *replicatedCoverageStore {
	return &replicatedCoverageStore{replicas: replicas, quorumTimeout: 2 * time.Minute, settleFor: 5 * time.Minute, pause: time.Second}
}

const (
	unsatisfiedQuorum = 286
	plainRead         = " SETTINGS select_sequential_consistency = 0" + jsonRows
	publicationRows   = "events.git_merge_publications"
	factRows          = "events.git_merge_fact_versions"
	nameRows          = "events.git_merge_repository_projects"
)

var (
	coverageWrittenRows = map[string]any{"git_merge_fact_versions": coverageFactRow{}, "git_merge_publications": publicationRow{},
		"git_merge_repository_projects": repositoryName{}}
	coverageReadOnlyRows = map[string][]string{
		"git_merge_proofs":        {"repo", "sha", "repository_id", "first_parent", "evidence", "files", "run_at"},
		"git_merge_newest":        {"project", "repo", "seq", "fault"},
		"git_merge_registrations": {"version", "project", "repository", "former_names", "start_at"},
		"github_pull_items":       {"repository_id", "number", "kind", "action", "merged", "merge_commit_sha", "base_ref", "merged_at", "received_at"},
	}
	coverageTables = []string{"git_merge_fact_versions", "git_merge_newest", "git_merge_proofs", "git_merge_publications",
		"git_merge_registrations", "git_merge_repository_projects", "github_pull_items"}
)

func columnNames(row any) string { return strings.Join(jsonColumns(row), ", ") }

func (s *replicatedCoverageStore) replicaSet(ctx context.Context) (map[string]string, error) {
	return (&clickhouseCodeStore{replicas: s.replicas}).coverReplicas(ctx, "git_merge_publications")
}

func (s *replicatedCoverageStore) sameReplicaSet(ctx context.Context) error {
	members, err := s.replicaSet(ctx)
	if err == nil && !maps.Equal(members, s.members) {
		err = fmt.Errorf("the replicas are %v, and the run began with %v", members, s.members)
	}
	return err
}

func (s *replicatedCoverageStore) open(ctx context.Context) error {
	members, err := s.replicaSet(ctx)
	if err != nil {
		return err
	}
	if len(members) == 0 {
		return errors.New("Keeper registers no replica of events.git_merge_publications")
	}
	s.members = members
	for _, replica := range s.replicas {
		found, err := (&clickhouseCodeStore{client: replica.client}).columns(ctx, coverageTables)
		if err != nil {
			return fmt.Errorf("read the columns of the replica at %s: %w", replica.address, err)
		}
		if err := missingColumns(found, coverageTables, coverageWrittenRows, coverageReadOnlyRows); err != nil {
			return fmt.Errorf("the replica at %s: %w", replica.address, err)
		}
		types, err := rowsOf[struct {
			Type string `json:"type"`
		}](ctx, replica.client, `SELECT type FROM system.columns
WHERE database = 'events' AND table = 'git_merge_proofs' AND name = 'files'`+jsonRows)
		if err != nil {
			return fmt.Errorf("read the type of events.git_merge_proofs.files at %s: %w", replica.address, err)
		}
		if len(types) != 1 || !strings.Contains(types[0].Type, "declarations Array(") || !strings.Contains(types[0].Type, "reason ") {
			return fmt.Errorf("events.git_merge_proofs.files at %s has no declarations and reason: its rows are not v5", replica.address)
		}
	}
	return nil
}

func (s *replicatedCoverageStore) registrations(ctx context.Context) ([]registration, error) {
	return rowsOf[registration](ctx, s.replicas[0].client, "SELECT "+columnNames(registration{})+
		" FROM events.git_merge_registrations ORDER BY version, project, repository"+committedRows)
}

func (s *replicatedCoverageStore) streams(ctx context.Context) ([]coverageStream, error) {
	return rowsOf[coverageStream](ctx, s.replicas[0].client, "SELECT DISTINCT project, repo FROM "+publicationRows+
		" WHERE phase = 'commit' ORDER BY project, repo"+committedRows)
}

func ofStream(stream coverageStream) string {
	return " WHERE project = " + quote(stream.Project) + " AND repo = " + quote(stream.Repo)
}

func (s *replicatedCoverageStore) newestCommit(ctx context.Context, stream coverageStream) (uint64, error) {
	var newest uint64
	for i, replica := range s.replicas {
		for _, sequential := range []uint8{0, 1} {
			rows, err := rowsOf[struct {
				Seq uint64 `json:"seq"`
			}](ctx, replica.client, fmt.Sprintf("SELECT max(seq) AS seq FROM %s%s AND phase = 'commit'"+
				" SETTINGS select_sequential_consistency = %d%s", publicationRows, ofStream(stream), sequential, jsonRows))
			if err != nil {
				return 0, fmt.Errorf("read the newest commit of %s/%s at %s: %w", stream.Project, stream.Repo, replica.address, err)
			}
			if len(rows) != 1 {
				return 0, fmt.Errorf("read the newest commit of %s/%s at %s: %d rows", stream.Project, stream.Repo, replica.address, len(rows))
			}
			if i == 0 && sequential == 0 {
				newest = rows[0].Seq
			}
			if rows[0].Seq != newest {
				return 0, fmt.Errorf("a commit of %s/%s is unresolved: the replica at %s answers number %d, and %d was read before",
					stream.Project, stream.Repo, replica.address, rows[0].Seq, newest)
			}
		}
	}
	return newest, nil
}

func (s *replicatedCoverageStore) base(ctx context.Context, stream coverageStream) (*basePublication, error) {
	seq, err := s.newestCommit(ctx, stream)
	if err != nil || seq == 0 {
		return nil, err
	}
	client := s.replicas[0].client
	commit := fmt.Sprintf("%s AND seq = %d AND phase = 'commit'", ofStream(stream), seq)
	rows, err := rowsOf[publicationRow](ctx, client, "SELECT "+columnNames(publicationRow{})+" FROM "+publicationRows+commit+committedRows)
	if err != nil {
		return nil, err
	}
	fault, err := s.fault(ctx, stream, seq)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("the newest publication of %s/%s changed while it was read", stream.Project, stream.Repo)
	}
	if fault == publicationUnconfirmed {
		if owned, err := s.owned(ctx, rows[0]); err != nil || owned != receiptOwned {
			return nil, errors.Join(fmt.Errorf("the unconfirmed commit of number %d of %s/%s is %s", seq, stream.Project, stream.Repo, owned), err)
		}
		if err := s.confirm(ctx, rows[0]); err != nil {
			return nil, err
		}
		if fault, err = s.fault(ctx, stream, seq); err != nil {
			return nil, err
		}
	}
	base := &basePublication{publicationRow: rows[0], fault: fault}
	receipts, err := s.receipts(ctx, base)
	if err != nil {
		return nil, err
	}
	if base.usable() && !base.follows(receipts) {
		base.fault = "base_not_predecessor"
	}
	if !base.usable() {
		return base, nil
	}
	claimed, err := s.sourcesClaimed(ctx, base)
	if err != nil {
		return nil, err
	}
	if !claimed {
		base.fault = "facts_outside_history"
		return base, nil
	}
	facts, err := rowsOf[storedFact](ctx, client, "SELECT "+columnNames(coverageFactRow{})+", content FROM "+factRows+base.named()+" ORDER BY fact_id"+committedRows)
	if err != nil {
		return nil, err
	}
	if len(facts) != len(base.Facts) {
		return nil, fmt.Errorf("publication %d of %s/%s names %d facts, and the store has %d", seq, stream.Project, stream.Repo, len(base.Facts), len(facts))
	}
	base.facts = facts
	return base, nil
}

func (s *replicatedCoverageStore) fault(ctx context.Context, stream coverageStream, seq uint64) (string, error) {
	newest, err := rowsOf[struct {
		Seq   uint64 `json:"seq"`
		Fault string `json:"fault"`
	}](ctx, s.replicas[0].client, "SELECT seq, fault FROM events.git_merge_newest"+ofStream(stream)+committedRows)
	if err != nil {
		return "", err
	}
	if len(newest) != 1 || newest[0].Seq != seq {
		return "", fmt.Errorf("the newest publication of %s/%s changed while it was read", stream.Project, stream.Repo)
	}
	return newest[0].Fault, nil
}

func (s *replicatedCoverageStore) namedElsewhere(ctx context.Context, project string, repositoryIDs []uint64) (bool, error) {
	if len(repositoryIDs) == 0 {
		return false, nil
	}
	listed := make([]string, len(repositoryIDs))
	for i, id := range repositoryIDs {
		listed[i] = strconv.FormatUint(id, 10)
	}
	among := " IN (" + strings.Join(listed, ", ") + ")"
	named := "SELECT (SELECT count() FROM " + publicationRows + " WHERE project != " + quote(project) + " AND (repository_id" + among +
		" OR arrayExists(id -> id" + among + ", segments.repository_id))) + (SELECT count() FROM " + factRows + " WHERE project != " + quote(project) +
		" AND repository_id" + among + ") + (SELECT count() FROM " + nameRows + " WHERE project != " + quote(project) +
		" AND repository_id" + among + ") AS rows" + plainRead
	for _, replica := range s.replicas {
		found, err := rowsOf[struct {
			Rows uint64 `json:"rows"`
		}](ctx, replica.client, named)
		if err != nil {
			return false, fmt.Errorf("read whether another project names the repository at %s: %w", replica.address, err)
		}
		if len(found) != 1 {
			return false, fmt.Errorf("read whether another project names the repository at %s: %d rows", replica.address, len(found))
		}
		if found[0].Rows > 0 {
			return true, nil
		}
	}
	return false, nil
}

func repositoryIDsOf(segments []coverageInterval) []*uint64 {
	ids := make([]*uint64, 0, len(segments)+1)
	for _, segment := range segments {
		ids = append(ids, segment.RepositoryID)
	}
	return ids
}

func (b *basePublication) named() string {
	return fmt.Sprintf(" WHERE project = %s AND (fact_id, content, version) IN (SELECT fact.1, fact.2, fact.3 FROM %s ARRAY JOIN facts AS fact%s AND seq = %d AND phase = 'commit')",
		quote(b.Project), publicationRows, ofStream(coverageStream{b.Project, b.Repo}), b.Seq)
}

func (s *replicatedCoverageStore) sourcesClaimed(ctx context.Context, base *basePublication) (bool, error) {
	project := " WHERE project = " + quote(base.Project)
	unclaimed := "SELECT count() AS unclaimed FROM " + factRows + base.named() + " AND (version, fact_id, content) NOT IN (SELECT version, fact.1, fact.2 FROM " +
		publicationRows + " ARRAY JOIN facts AS fact" + project + " AND phase = 'commit' AND fact.3 = version AND version IN (SELECT version FROM " + factRows + base.named() +
		") AND (repo, seq, version) IN (SELECT repo, seq, version FROM " + publicationRows + project + " AND phase = 'claim'))" + committedRows
	for _, replica := range s.replicas {
		rows, err := rowsOf[struct {
			Unclaimed uint64 `json:"unclaimed"`
		}](ctx, replica.client, unclaimed)
		if err != nil {
			return false, fmt.Errorf("read the claims of the publications that wrote the facts at %s: %w", replica.address, err)
		}
		if len(rows) != 1 || rows[0].Unclaimed > 0 {
			return false, nil
		}
	}
	return true, nil
}

func (s *replicatedCoverageStore) receipts(ctx context.Context, base *basePublication) ([]publicationReceipt, error) {
	var first []publicationReceipt
	for i, replica := range s.replicas {
		rows, err := rowsOf[publicationReceipt](ctx, replica.client, fmt.Sprintf("SELECT %s FROM %s WHERE project = %s AND (repo = %s AND seq IN (%d, %d) OR version = %s)"+
			" ORDER BY repo, seq, phase, version%s", columnNames(publicationReceipt{}), publicationRows, quote(base.Project), quote(base.Repo), base.Seq-1, base.Seq,
			quote(base.BaseVersion), committedRows))
		if err != nil {
			return nil, fmt.Errorf("read what publication %d of %s/%s follows at %s: %w", base.Seq, base.Project, base.Repo, replica.address, err)
		}
		if i == 0 {
			first = rows
		} else if !slices.Equal(rows, first) {
			return nil, fmt.Errorf("the replica at %s has other rows than the first of what publication %d of %s/%s follows", replica.address, base.Seq, base.Project, base.Repo)
		}
	}
	return first, nil
}

func (b *basePublication) follows(receipts []publicationReceipt) bool {
	committed := func(version string, at func(publicationReceipt) bool) bool {
		commits, claimed := 0, false
		for _, row := range receipts {
			switch {
			case !at(row):
			case row.Phase == "commit" && row.Version != version:
				return false
			case row.Phase == "commit":
				commits++
			case row.Phase == "claim" && row.Version == version:
				claimed = true
			}
		}
		return commits == 1 && claimed
	}
	if !committed(b.Version, func(row publicationReceipt) bool { return row.Repo == b.Repo && row.Seq == b.Seq }) {
		return false
	}
	return b.BaseVersion == "" || committed(b.BaseVersion, func(row publicationReceipt) bool {
		if b.Seq == 1 {
			return row.Repo != b.Repo && row.Version == b.BaseVersion
		}
		return row.Repo == b.Repo && row.Seq+1 == b.Seq
	})
}

const publicationUnconfirmed = "publication_unconfirmed"

func (b *basePublication) usable() bool {
	return b.fault == "" || b.fault == "newer_receipt_unresolved"
}

func (s *replicatedCoverageStore) closes(ctx context.Context, repositoryID uint64, branch string) ([]storedClose, error) {
	return rowsOf[storedClose](ctx, s.replicas[0].client, fmt.Sprintf(`SELECT DISTINCT number, merge_commit_sha, base_ref,
    toUInt8(isNotNull(merged_at)) AS has_merged_at, ifNull(merged_at, received_at) AS at
FROM events.github_pull_items
WHERE repository_id = %d AND kind = 'pr' AND action = 'closed' AND merged AND base_ref IN ('', %s)`, repositoryID, quote(branch))+plainRead)
}

func (s *replicatedCoverageStore) proofs(ctx context.Context, names []string) ([]proofRead, error) {
	const from = " FROM events.git_merge_proofs"
	columns, where := "SELECT repo, sha, repository_id, first_parent, evidence, files, run_at"+from, " WHERE repo IN ("+quotedList(names)+")"
	reads := make([]proofRead, len(s.replicas))
	var unread []error
	for i, replica := range s.replicas {
		var err error
		if reads[i].payload, err = rowsOf[sourceRow](ctx, replica.client, columns+" FINAL"+where+committedRows); err != nil {
			unread = append(unread, fmt.Errorf("read the confirmed rows of events.git_merge_proofs at %s: %w", replica.address, err))
		}
		if reads[i].rows, err = rowsOf[sourceRow](ctx, replica.client, columns+where+
			" AND (repo, sha, run_at) IN (SELECT repo, sha, max(run_at)"+from+where+" GROUP BY repo, sha)"+plainRead); err != nil {
			unread = append(unread, fmt.Errorf("read every newest row of events.git_merge_proofs at %s: %w", replica.address, err))
		}
	}
	return reads, errors.Join(unread...)
}

func (s *replicatedCoverageStore) latest(ctx context.Context, project string, repositoryID uint64) ([]publishedResult, error) {
	published := fmt.Sprintf(" FROM %s WHERE project = %s AND repository_id = %d AND isNotNull(source_run_at)"+
		" AND (kind = %s OR version IN (SELECT version FROM %s WHERE project = %s AND phase = 'commit'))",
		factRows, quote(project), repositoryID, quote(kindConflict), publicationRows, quote(project))
	return rowsOf[publishedResult](ctx, s.replicas[0].client, "SELECT DISTINCT sha, source_run_at, first_parent, proof_rule, evidence, files, kind = "+quote(kindConflict)+" AS tied"+published+
		" AND (sha, source_run_at) IN (SELECT sha, max(source_run_at)"+published+" GROUP BY sha)"+committedRows)
}

func (s *replicatedCoverageStore) nameHeld(ctx context.Context, name repositoryName) (bool, error) {
	for _, replica := range s.replicas {
		rows, err := rowsOf[repositoryName](ctx, replica.client, fmt.Sprintf("SELECT DISTINCT %s FROM %s WHERE repository_id = %d%s",
			columnNames(name), nameRows, name.RepositoryID, committedRows))
		if err != nil {
			return false, fmt.Errorf("read which projects name repository %d at %s: %w", name.RepositoryID, replica.address, err)
		}
		if len(rows) < 2 && !slices.Contains(rows, name) {
			return false, nil
		}
	}
	return true, nil
}

func (s *replicatedCoverageStore) name(ctx context.Context, project string, repositoryIDs []uint64) error {
	for _, id := range slices.Compact(slices.Sorted(slices.Values(repositoryIDs))) {
		name := repositoryName{id, project}
		held, err := s.nameHeld(ctx, name)
		if err != nil {
			return err
		}
		if held {
			continue
		}
		sent := s.insert(ctx, nameRows, "deduplicate_insert = 'disable'", "", rowsBody([]repositoryName{name}))
		err = s.until(ctx, func() (bool, error) {
			var err error
			held, err = s.nameHeld(ctx, name)
			return err == nil && held, err
		})
		if err != nil || !held {
			return &unconfirmedInsert{table: "git_merge_repository_projects",
				err: errors.Join(fmt.Errorf("the name of repository %d in %s is not on every replica", id, project), sent, err)}
		}
	}
	return nil
}

func (s *replicatedCoverageStore) remember(ctx context.Context, conflicts []coverageFactRow) error {
	for _, row := range conflicts {
		if err := s.name(ctx, row.Project, []uint64{row.RepositoryID}); err != nil {
			return err
		}
	}
	if err := s.insert(ctx, factRows, "deduplicate_insert = 'disable'", "", rowsBody(conflicts)); err != nil {
		return &unconfirmedInsert{table: "git_merge_fact_versions", err: err}
	}
	for _, replica := range s.replicas {
		if _, err := confirmRows(ctx, replica, conflicts); err != nil {
			return &unconfirmedInsert{table: "git_merge_fact_versions", err: err}
		}
	}
	return nil
}

func confirmRows(ctx context.Context, replica replicaClient, sent []coverageFactRow) ([]storedFact, error) {
	if len(sent) == 0 {
		return nil, nil
	}
	sent = slices.SortedFunc(slices.Values(sent), func(a, b coverageFactRow) int { return cmp.Compare(a.FactID, b.FactID) })
	stored, err := rowsOf[storedFact](ctx, replica.client, "SELECT "+columnNames(coverageFactRow{})+", content FROM "+factRows+
		" WHERE project = "+quote(sent[0].Project)+" AND version = "+quote(sent[0].Version)+" ORDER BY toString(fact_id)"+committedRows)
	if err != nil {
		return nil, fmt.Errorf("read the new facts at %s: %w", replica.address, err)
	}
	if len(stored) != len(sent) {
		return nil, fmt.Errorf("the replica at %s has %d of the %d new facts", replica.address, len(stored), len(sent))
	}
	for n, fact := range stored {
		if !reflect.DeepEqual(fact.coverageFactRow, sent[n]) || fact.Content == "" {
			return nil, fmt.Errorf("the replica at %s has other content for the new fact %s", replica.address, sent[n].FactID)
		}
	}
	return stored, nil
}

func (s *replicatedCoverageStore) insert(ctx context.Context, table, settings, source string, row []byte) error {
	statement := fmt.Sprintf("INSERT INTO %s SETTINGS %s, async_insert = 0, insert_quorum = %d, insert_quorum_parallel = 0, insert_quorum_timeout = %d, "+
		"input_format_skip_unknown_fields = 0, input_format_json_ignore_unknown_keys_in_named_tuple = 0, input_format_null_as_default = 0%s FORMAT JSONEachRow\n%s",
		table, settings, len(s.members), s.quorumTimeout.Milliseconds(), source, row)
	return s.until(ctx, func() (bool, error) {
		err := s.replicas[0].client.Exec(ctx, statement)
		return !telemetry.IsCode(err, unsatisfiedQuorum), err
	})
}

func (s *replicatedCoverageStore) until(ctx context.Context, attempt func() (done bool, err error)) error {
	deadline := time.Now().Add(s.settleFor)
	for {
		done, err := attempt()
		if done || !time.Now().Before(deadline) {
			return err
		}
		if slept := sleepOrDone(ctx, s.pause); slept != nil {
			return errors.Join(err, slept)
		}
	}
}

func (s *replicatedCoverageStore) publish(ctx context.Context, row publicationRow, former *basePublication, fresh []coverageFactRow, kept []storedFact) error {
	var repositoryIDs []uint64
	for _, fact := range fresh {
		repositoryIDs = append(repositoryIDs, fact.RepositoryID)
	}
	for _, id := range append(repositoryIDsOf(row.Segments), row.RepositoryID) {
		if id != nil {
			repositoryIDs = append(repositoryIDs, *id)
		}
	}
	if err := s.name(ctx, row.Project, repositoryIDs); err != nil {
		return err
	}
	if len(fresh) > 0 {
		if err := s.insert(ctx, factRows, "deduplicate_insert = 'disable'", "", rowsBody(fresh)); err != nil {
			return &unconfirmedInsert{table: "git_merge_fact_versions", err: err}
		}
	}
	var err error
	if row.Facts, err = s.confirmFacts(ctx, row, fresh, kept); err != nil {
		return fmt.Errorf("confirm the facts on every replica: %w", err)
	}
	claim := row
	claim.Phase, claim.Facts, claim.Segments = "claim", []namedFact{}, []coverageInterval{}
	if err := s.send(ctx, claim); err != nil {
		return &unconfirmedInsert{table: "git_merge_publications", err: fmt.Errorf("claim number %d: %w", row.Seq, err)}
	}
	if owned, err := s.owned(ctx, claim); err != nil || owned != receiptOwned {
		return errors.Join(fmt.Errorf("the claim of number %d is %s, so no commit was sent", row.Seq, owned), err)
	}
	if err := s.sameReplicaSet(ctx); err != nil {
		return fmt.Errorf("the replicas changed during the run, so no commit of number %d was sent: %w", row.Seq, err)
	}
	if former != nil {
		if newest, err := s.newestCommit(ctx, coverageStream{former.Project, former.Repo}); err != nil || newest != former.Seq {
			return errors.Join(fmt.Errorf("the former name %s has commit %d, and the run read commit %d, so no commit was sent", former.Repo, newest, former.Seq), err)
		}
	}
	row.Phase = "commit"
	sent := s.send(ctx, row)
	owned, err := s.settled(ctx, row)
	switch {
	case err == nil && owned == receiptOwned:
		return s.confirm(ctx, row)
	case err == nil && owned == receiptLost:
		return fmt.Errorf("another attempt committed number %d first", row.Seq)
	}
	return &unconfirmedInsert{table: "git_merge_publications", err: errors.Join(fmt.Errorf("the commit of number %d is unresolved", row.Seq), sent, err)}
}

func (s *replicatedCoverageStore) confirm(ctx context.Context, row publicationRow) error {
	if err := s.sameReplicaSet(ctx); err != nil {
		return &unconfirmedInsert{table: "git_merge_publications", err: fmt.Errorf("the replicas changed before number %d was confirmed: %w", row.Seq, err)}
	}
	row.Phase, row.Facts, row.Segments = "confirm", []namedFact{}, []coverageInterval{}
	sent := s.send(ctx, row)
	if owned, err := s.settled(ctx, row); err != nil || owned != receiptOwned {
		return &unconfirmedInsert{table: "git_merge_publications", err: errors.Join(fmt.Errorf("the confirmation of number %d is %s", row.Seq, owned), sent, err)}
	}
	return nil
}

func (s *replicatedCoverageStore) settled(ctx context.Context, row publicationRow) (receipt, error) {
	var owned receipt
	err := s.until(ctx, func() (bool, error) {
		var err error
		owned, err = s.owned(ctx, row)
		return err == nil && owned != receiptUnresolved, err
	})
	return owned, err
}

func (s *replicatedCoverageStore) send(ctx context.Context, row publicationRow) error {
	token, guard := fmt.Sprintf("%s/%s/%d", row.Project, row.Repo, row.Seq), "seq = (SELECT max(seq) + 1"
	switch row.Phase {
	case "claim":
		token += "/" + row.Version
	case "confirm":
		token, guard = token+"/"+row.Version+"/confirm", "(seq, version) IN (SELECT seq, version"
	}
	return s.insert(ctx, publicationRows, "deduplicate_insert = 'enable', insert_deduplication_token = "+quote(token)+", select_sequential_consistency = 1",
		" SELECT * FROM input() WHERE "+guard+" FROM "+publicationRows+ofStream(coverageStream{row.Project, row.Repo})+" AND phase = 'commit')", rowsBody([]publicationRow{row}))
}

type receipt string

const (
	receiptOwned      receipt = "on every replica"
	receiptLost       receipt = "another attempt's"
	receiptUnresolved receipt = "unresolved"
)

func (s *replicatedCoverageStore) owned(ctx context.Context, row publicationRow) (receipt, error) {
	where := fmt.Sprintf("%s AND seq = %d AND phase = %s", ofStream(coverageStream{row.Project, row.Repo}), row.Seq, quote(row.Phase))
	if row.Phase != "commit" {
		where += " AND version = " + quote(row.Version)
	}
	for _, replica := range s.replicas {
		rows, err := rowsOf[publicationRow](ctx, replica.client, "SELECT "+columnNames(row)+" FROM "+publicationRows+where+committedRows)
		if err != nil {
			return receiptUnresolved, fmt.Errorf("read number %d back at %s: %w", row.Seq, replica.address, err)
		}
		switch {
		case len(rows) == 0:
			return receiptUnresolved, nil
		case len(rows) > 1 || !reflect.DeepEqual(rows[0], row):
			return receiptLost, nil
		}
	}
	return receiptOwned, nil
}

func (s *replicatedCoverageStore) confirmFacts(ctx context.Context, row publicationRow, fresh []coverageFactRow, kept []storedFact) ([]namedFact, error) {
	named := make([]namedFact, 0, len(fresh)+len(kept))
	for _, fact := range kept {
		named = append(named, namedFact{fact.FactID, fact.Content, fact.Version})
	}
	if len(fresh)+len(kept) == 0 {
		return named, nil
	}
	carried := len(named)
	for i, replica := range s.replicas {
		stored, err := confirmRows(ctx, replica, fresh)
		if err != nil {
			return nil, err
		}
		if i == 0 {
			for _, fact := range stored {
				named = append(named, namedFact{fact.FactID, fact.Content, fact.Version})
			}
		}
		pairs, err := rowsOf[namedFact](ctx, replica.client, "SELECT "+columnNames(namedFact{})+" FROM "+factRows+" WHERE project = "+quote(row.Project)+committedRows)
		if err != nil {
			return nil, fmt.Errorf("read the facts to name at %s: %w", replica.address, err)
		}
		held := make(map[string][]namedFact, len(pairs))
		for _, pair := range pairs {
			held[pair.FactID] = append(held[pair.FactID], pair)
		}
		for n, fact := range named {
			if got := held[fact.FactID]; len(got) != 1 || got[0] != fact {
				return nil, fmt.Errorf("the replica at %s has not one row of fact %s with its published content and version (carried: %t)", replica.address, fact.FactID, n < carried)
			}
		}
	}
	return named, nil
}
