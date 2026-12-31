package delivery

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (t *MergeBotTeller) MainFailureWriter(document string, lastPackageCommit func(context.Context, string, string, string) (string, error)) func(context.Context, mergebot.Staging, int, string, map[string]string) error {
	return func(ctx context.Context, staging mergebot.Staging, push int, commit string, failures map[string]string) error {
		if len(failures) == 0 {
			return nil
		}
		if document == "" {
			return errors.New("the merge bot's main failure document is not configured")
		}
		return t.writeMainFailures(ctx, document, lastPackageCommit, staging, push, commit, failures,
			mainFailureEntry{ownerAt: commit, label: "Build evidence", commitColumn: "Main commit"})
	}
}

// FlakyTestWriter writes the flaky tests of a staging's second run (R5) on main's failure document:
// each row names the second run, the staging commit, the first run's evidence and the owner of the
// fix, read from the package history at the staging's base.
func (t *MergeBotTeller) FlakyTestWriter(document string, lastPackageCommit func(context.Context, string, string, string) (string, error)) func(context.Context, mergebot.Staging, int, string, map[string]string) error {
	return func(ctx context.Context, staging mergebot.Staging, push int, commit string, flaky map[string]string) error {
		if len(flaky) == 0 {
			return nil
		}
		if document == "" {
			return errors.New("the merge bot's main failure document is not configured")
		}
		if staging.BaseSHA == "" {
			return errors.New("a flaky test record needs the staging's base")
		}
		return t.writeMainFailures(ctx, document, lastPackageCommit, staging, push, commit, flaky,
			mainFailureEntry{ownerAt: staging.BaseSHA, label: "Flaky: failed, then passed when run once more", commitColumn: "Staging commit"})
	}
}

// mainFailureEntry is how the rows of one write read: the commit whose package history names each
// fix owner, the label of the evidence link and the header of the commit column.
type mainFailureEntry struct {
	ownerAt, label, commitColumn string
}

func (t *MergeBotTeller) writeMainFailures(ctx context.Context, document string, lastPackageCommit func(context.Context, string, string, string) (string, error), staging mergebot.Staging, push int, commit string, failures map[string]string, entry mainFailureEntry) error {
	s := t.s
	pool := s.Deps.Store.Pool
	artifact, err := core.LoadArtifactRowByID(ctx, pool, document)
	if err != nil {
		return err
	}
	if artifact.Kind != "doc" || artifact.SessionID != nil || (artifact.IssueKey == nil && artifact.Project == "") {
		return errors.New("the merge bot's main failure record needs a project or issue document")
	}
	owner := core.OwnerForArtifact(artifact)
	if err := core.OpenOwnerRefusal(ctx, pool, owner, core.RefusedWhenClosed); err != nil {
		return err
	}
	fallback, err := (&Server{Server: s}).mainFailureOwner(ctx, artifact)
	if err != nil {
		return err
	}
	text, err := s.Deps.Docs.Text(ctx, document)
	if err != nil {
		return err
	}
	run := fmt.Sprintf("%s %s/%d", staging.Repo, staging.ID, push)
	group := staging.Group.String()
	packageOwners := map[string]string{}
	var rows []mainFailureRow
	for _, Target := range slices.Sorted(maps.Keys(failures)) {
		row := mainFailureRow{Target: failureMarkdownCell(Target), evidence: failures[Target]}
		link, err := url.Parse(row.evidence)
		if err != nil || link.Scheme != "https" || link.Host == "" || link.User != nil || strings.ContainsAny(row.evidence, "<>\r\n") {
			return errors.New("a main failure has no accepted HTTPS build-object link")
		}
		if row.present(text, run, commit) {
			continue
		}
		row.owner = fallback
		if pkg, _, ok := strings.Cut(strings.TrimPrefix(Target, "//"), ":"); ok && strings.HasPrefix(Target, "//") {
			person, seen := packageOwners[pkg]
			if !seen {
				changed, err := lastPackageCommit(ctx, staging.Repo, entry.ownerAt, pkg)
				if err != nil {
					return err
				}
				person, err = (&Server{Server: s}).mainFailurePackageOwner(ctx, staging.Repo, changed)
				if err != nil {
					return err
				}
				packageOwners[pkg] = person
			}
			if person != "" {
				row.owner = person
			}
		}
		if row.owner == "" {
			return errors.New("the failure record has no named fix owner")
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return nil
	}
	return (&Server{Server: s}).appendMainFailureRows(ctx, artifact, run, group, commit, rows, entry)
}

const mainFailurePerson = `coalesce(
	nullif(case when i.claimed_by->>'kind'='user' then i.claimed_by->>'id' else i.claimed_by->>'owner' end,''),
	nullif(i.assignee,''),nullif(i.claimed_by->>'id',''),'')`

func (s *Server) mainFailureOwner(ctx context.Context, artifact model.Artifact) (string, error) {
	var person string
	pool := s.Deps.Store.Pool
	if artifact.IssueKey == nil {
		err := pool.QueryRow(ctx, `select default_assignee from projects where key=$1`, artifact.Project).Scan(&person)
		return person, err
	}
	err := pool.QueryRow(ctx, `select `+mainFailurePerson+` from issues i where i.key=$1`, *artifact.IssueKey).Scan(&person)
	return person, err
}

func (s *Server) mainFailurePackageOwner(ctx context.Context, repo, commit string) (string, error) {
	if commit == "" {
		return "", nil
	}
	var person string
	err := s.Deps.Store.Pool.QueryRow(ctx, `select `+mainFailurePerson+`
		from pull_request_heads h join issues i on i.key=h.issue_key
		where lower(h.repo)=lower($1) and h.merge_commit_sha=$2 and h.state='merged' and h.attribution_complete
		order by h.number limit 1`, repo, commit).Scan(&person)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return person, err
}

type mainFailureRow struct {
	Target, evidence, owner string
}

func (r mainFailureRow) present(markdown, run, commit string) bool {
	for line := range strings.Lines(markdown) {
		if strings.HasPrefix(line, "|") && strings.Contains(line, "`"+r.Target+"`") &&
			strings.Contains(line, "`"+run+"`") && strings.Contains(line, "`"+commit+"`") &&
			(strings.Contains(line, "("+r.evidence+")") || strings.Contains(line, "(<"+r.evidence+">)")) {
			return true
		}
	}
	return false
}

func failureMarkdownCell(value string) string {
	return strings.NewReplacer("\\", "\\\\", "|", "\\|", "`", "\\`", "<", "&lt;", ">", "&gt;", "\r", " ", "\n", " ").Replace(value)
}

func (s *Server) appendMainFailureRows(ctx context.Context, artifact model.Artifact, run, group, commit string, rows []mainFailureRow, entry mainFailureEntry) error {
	text, token, err := s.Deps.Docs.TextWithToken(ctx, artifact.ID)
	if err != nil {
		return err
	}
	var entries strings.Builder
	for _, row := range rows {
		if !row.present(text, run, commit) {
			fmt.Fprintf(&entries, "| `%s` | `%s` | `%s` | `%s` | [%s](<%s>) | %s |\n",
				row.Target, run, group, commit, entry.label, row.evidence, failureMarkdownCell(row.owner))
		}
	}
	if entries.Len() == 0 {
		return nil
	}
	owner := core.OwnerForArtifact(artifact)
	ctx, load := s.Deps.Docs.LoadBeforeLock(ctx, artifact.ID, *store.OwnerOf(artifact.IssueKey, &artifact.ID))
	tx, err := s.BeginInTurnLoading(ctx, load, func(ctx context.Context, tx pgx.Tx) error {
		if err := s.RequireOpenOwner(ctx, tx, owner); err != nil {
			return err
		}
		if err := core.RefuseRetiredUnderOwnerLock(ctx, tx, artifact, artifact.Name); err != nil {
			return err
		}
		return core.RefuseDeletedUnderOwnerLock(ctx, tx, artifact.ID)
	})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	documentCtx, ledger := s.Deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	actor := model.Actor{Kind: "system", ID: "merge-bot"}
	markdown := "| Target | Staging run | Group | " + entry.commitColumn + " | Evidence | Fix owner |\n| --- | --- | --- | --- | --- | --- |\n" + entries.String()
	_, err = s.Deps.Docs.ApplyOps(documentCtx, artifact.ID, []model.EditOp{{Op: "insert", After: "end", Markdown: markdown}}, actor, &model.EditPrecondition{Document: token})
	if err != nil {
		return err
	}
	version, err := s.Deps.Docs.SnapshotVersion(documentCtx, artifact.ID, actor)
	if err != nil {
		return err
	}
	var published *model.Event
	if version.Wrote {
		published, err = s.CommitArtifactVersionEvent(ledger, owner, actor, artifact.ID, artifact.Name, version, nil)
		if err != nil {
			return err
		}
	}
	if err := ledger.Commit(ctx); err != nil {
		return err
	}
	s.Publish(ctx, core.AppendedEvents(published)...)
	return nil
}
