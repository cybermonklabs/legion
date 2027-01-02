package issues

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func timelineGeneratedTaskLabel(task workflowstore.PlanTask, previousLabel, title string, onlyGenerated bool) string {
	if label := contracts.FirstNonEmptyLine(task.Text); label != "" {
		return label
	}
	if onlyGenerated && (previousLabel == "" || previousLabel == task.ID) {
		return title
	}
	return previousLabel
}

func timelineChildPlanTasks(child timelineChildIssue, history workflowstore.IssuePlans, selected *workflowstore.MadePlan,
	doc *timelineChildPlanDocument, excluded map[string]bool, generated map[string]bool) []timelineTask {
	roster := issueTimeline{IssueKey: child.Key}
	if doc != nil && doc.readable {
		suppressed := make(map[string]bool)
		for _, block := range doc.Blocks {
			if excluded[refs.BlockAddress(doc.RefKey, block.ID)] {
				suppressed[block.ID] = true
			}
		}
		roster.addDocumentTasks(&doc.IssuePlanDocument, make(map[string]string), suppressed)
	}
	if selected == nil {
		return roster.Tasks
	}
	if len(roster.Tasks) != 0 {
		blockKeys := make(map[string]string, len(selected.Plan.Tasks))
		for _, task := range selected.Plan.Tasks {
			blockKeys[cmp.Or(task.BlockID, task.ID)] = task.TaskKey()
		}
		for i := range roster.Tasks {
			roster.Tasks[i].planTaskKey = blockKeys[roster.Tasks[i].Key]
		}
	}
	if len(generated) == 0 {
		return roster.Tasks
	}
	labels := make(map[string]string)
	for _, made := range history.Versions {
		if document := made.Plan.Document; document != nil && (doc == nil || document.ArtifactID != doc.ID) {
			continue
		}
		for _, task := range made.Plan.Tasks {
			if task.BlockID == "" && generated[task.ID] {
				if label := contracts.FirstNonEmptyLine(task.Text); label != "" {
					labels[task.ID] = label
				}
			}
		}
	}
	for _, task := range selected.Plan.Tasks {
		if generated[task.ID] {
			label := timelineGeneratedTaskLabel(task, labels[task.ID], child.Title, len(generated) == 1)
			roster.Tasks = append(roster.Tasks, timelineStoredPlanTask(task, label))
		}
	}
	return roster.Tasks
}

var timelineChildPlanHistory = `
	select w.artifact::text, v.number, ` + versions.TextOf("v") + `, coalesce(` + versions.SchemaVersionOf("v") + `, 0)
	from unnest($1::uuid[], $2::int[], $3::int[], $4::timestamptz[]) w(artifact, newest, selected_version, selected_at)
	join artifact_versions v on v.artifact_id = w.artifact
		and v.number >= coalesce(nullif(w.selected_version, 0), (select number from artifact_versions
			where artifact_id = w.artifact and created_at <= w.selected_at order by number desc limit 1), 1)
		and v.number < w.newest`

func readTimelineChildGeneratedTasks(ctx context.Context, q pgx.Tx, codec doctext.Codec, selected map[string]*workflowstore.MadePlan,
	documents map[string]*timelineChildPlanDocument) (map[string]map[string]bool, error) {
	generated := make(map[string]map[string]bool)
	historical := make(map[string]map[string]bool)
	var artifacts []string
	var newest, selectedVersions []int
	var selectedAt []time.Time
	for issue, plan := range selected {
		doc := documents[issue]
		if doc == nil && plan.Plan.Document != nil || doc != nil && !doc.readable {
			continue
		}
		candidates := make(map[string]bool)
		for _, task := range plan.Plan.Tasks {
			if task.BlockID == "" {
				candidates[task.ID] = true
			}
		}
		if doc != nil {
			for _, block := range doc.Blocks {
				if block.Type == versions.PlanTaskBlockType {
					delete(candidates, block.ID)
				}
			}
			if doc.version > 1 && len(candidates) != 0 {
				historical[doc.ID] = candidates
				artifacts = append(artifacts, doc.ID)
				newest = append(newest, doc.version)
				var version int
				if plan.Plan.Document != nil {
					version = plan.Plan.Document.Version
				}
				selectedVersions = append(selectedVersions, version)
				selectedAt = append(selectedAt, plan.Made)
			}
		}
		generated[issue] = candidates
	}
	if len(artifacts) == 0 {
		return generated, nil
	}
	readHistory := func(first, end int) (error, error) {
		return documentkit.ReadOnSavepoint(ctx, q, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, timelineChildPlanHistory, artifacts[first:end], newest[first:end], selectedVersions[first:end], selectedAt[first:end])
			if err != nil {
				return err
			}
			var artifact string
			var version versions.Stored
			var markdown *string
			_, err = pgx.ForEachRow(rows, []any{&artifact, &version.Number, &markdown, &version.SchemaVersion}, func() error {
				candidates := historical[artifact]
				if markdown == nil || len(candidates) == 0 {
					return nil
				}
				version.Text = *markdown
				err := removeAuthoredTimelineTasks(ctx, codec, version, candidates)
				if failed := doctext.Unanswered(ctx, err); failed != nil {
					return docs.NoAnswer(artifact, failed)
				}
				if err != nil {
					slog.WarnContext(ctx, "dispatch: unreadable earlier plan version in descendant timeline", "artifact", artifact, "version", version.Number, "error", err)
					clear(candidates)
				}
				return nil
			})
			return err
		})
	}
	readErr, restoreErr := readHistory(0, len(artifacts))
	if restoreErr != nil {
		return nil, errors.Join(readErr, restoreErr)
	}
	if store.ReadSQLState(readErr).Is(pgerrcode.DataCorrupted, pgerrcode.CharacterNotInRepertoire) {
		for i, artifact := range artifacts {
			readErr, restoreErr := readHistory(i, i+1)
			if restoreErr != nil {
				return nil, errors.Join(readErr, restoreErr)
			}
			if store.ReadSQLState(readErr).Is(pgerrcode.DataCorrupted, pgerrcode.CharacterNotInRepertoire) {
				slog.WarnContext(ctx, "dispatch: unreadable earlier plan versions in descendant timeline", "artifact", artifact, "error", readErr)
				clear(historical[artifact])
			} else if readErr != nil {
				return nil, fmt.Errorf("read descendant plan task provenance for timeline: %w", readErr)
			}
		}
		return generated, nil
	}
	if readErr != nil {
		return nil, fmt.Errorf("read descendant plan task provenance for timeline: %w", readErr)
	}
	return generated, nil
}

func removeAuthoredTimelineTasks(ctx context.Context, codec doctext.Codec, version versions.Stored, candidates map[string]bool) error {
	if err := version.AdmitWith(ctx, codec); err != nil {
		return err
	}
	ids, err := versions.StoredPlanTaskIDs(ctx, codec, version.Text)
	if err != nil {
		return err
	}
	for _, id := range ids {
		delete(candidates, id)
	}
	return nil
}
