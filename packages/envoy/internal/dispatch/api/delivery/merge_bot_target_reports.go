package delivery

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// MergeBotTargetReportsQuery is the query of GET /api/internal/merges. kind names what the call
// reads, and the merge bot's target reports are its one kind.
type MergeBotTargetReportsQuery struct {
	Kind   string `query:"kind" required:"true" enum:"target_reports" description:"What the call reads: target_reports, the test results and selection of the complete accepted build-service runs at a staging commit."`
	Repo   string `query:"repo" required:"true" description:"The repository, as owner/name."`
	Commit string `query:"commit" required:"true" description:"The staging commit, as 40 hexadecimal characters."`
}

// MergeBotTargetReportsPage is the answer of GET /api/internal/merges?kind=target_reports: each
// complete accepted batch of the commit, in one page.
type MergeBotTargetReportsPage struct {
	Items []mergebot.BuildTargetReportBatch `json:"items" nullable:"false"`
	Total int                               `json:"total" description:"The number of batches of the commit."`
	Next  *string                           `json:"next" description:"Always null: the one page holds every batch of the commit."`
}

// GetMergeBotTargetReports reads the batches before the caller's projects, so that a batch that
// is stored after a change of the caller's projects is never blanked by the projects of before.
// It reads the projects again after the batches (ViewerOf): the request's viewer, which the
// router resolves before the handler, holds the projects of before the batch read.
func (s *Server) GetMergeBotTargetReports(w http.ResponseWriter, r *http.Request) {
	q := core.V2Query[MergeBotTargetReportsQuery](r)
	if q.Kind == "" {
		core.WriteError(w, r, apicode.InvalidQuery, "kind names what the call reads: target_reports")
		return
	}
	owner, name, err := checkkit.ParseSourceRepo(q.Repo)
	if err != nil {
		core.WriteError(w, r, apicode.InvalidRepository, fmt.Sprintf(`repo must name a repository "owner/name" (got %q)`, q.Repo))
		return
	}
	if !commitid.Valid(q.Commit) {
		core.WriteError(w, r, apicode.InvalidQuery, "commit is the staging commit: "+commitid.Words)
		return
	}
	if s.Deps.MergeBot == nil {
		core.WriteError(w, r, apicode.FeatureOff, "this Dispatch holds no merge bot records")
		return
	}
	caller, _, ok := s.AdmittedCaller(w, r)
	if !ok {
		return
	}
	if _, err := s.ReadyPool(); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	repo := owner + "/" + name
	batches, err := s.Deps.MergeBot.TargetReportBatches(r.Context(), repo, q.Commit)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	viewer, err := s.ViewerOf(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := blankMergeBotTargetReports(r.Context(), s.Deps.Store.Pool, s.Deps.MergeBot, viewer, repo, batches); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if batches == nil {
		batches = []mergebot.BuildTargetReportBatch{}
	}
	routing.WriteJSON(w, http.StatusOK, MergeBotTargetReportsPage{Items: batches, Total: len(batches)})
}

// blankMergeBotTargetReports keeps, of a batch that holds a pull request the viewer does not see,
// its run, commit, results and members, and blanks each target, test case, failure and selected
// target, as the staging page blanks the tests of such a batch.
func blankMergeBotTargetReports(ctx context.Context, q store.Queryer, reads core.MergeBotJournalReads, viewer model.Viewer, repo string, batches []mergebot.BuildTargetReportBatch) error {
	if len(batches) == 0 || access.SeesEveryRow(viewer) {
		return nil
	}
	var stagings []uuid.UUID
	var numbers []int
	for _, batch := range batches {
		staging, _, _ := strings.Cut(batch.Run, "/")
		if id, err := uuid.Parse(staging); err == nil {
			stagings = append(stagings, id)
		}
		numbers = append(numbers, mergeBotTargetReportNumbers(batch)...)
	}
	ranked, err := readMergeBotStagingMembers(ctx, reads, viewer, repo, stagings)
	if err != nil {
		return err
	}
	sight, err := readMergeBotSight(ctx, q, viewer, repo, ranked, numbers)
	if err != nil {
		return err
	}
	for i := range batches {
		batch := &batches[i]
		hidden := false
		for _, number := range mergeBotTargetReportNumbers(*batch) {
			hidden = hidden || sight.hidden[number]
		}
		if !hidden {
			continue
		}
		for j := range batch.Reports {
			report := &batch.Reports[j]
			report.Target, report.Failure = "", ""
			for k := range report.Cases {
				report.Cases[k].Name = ""
			}
		}
		if sel := batch.Selection; sel != nil {
			for _, labels := range [][]string{sel.Reached, sel.Universe, sel.NotSelected} {
				clear(labels)
			}
		}
	}
	return nil
}

func mergeBotTargetReportNumbers(batch mergebot.BuildTargetReportBatch) []int {
	var numbers []int
	for _, report := range batch.Reports {
		for _, member := range report.Members {
			numbers = append(numbers, member.Number)
		}
	}
	if batch.Selection != nil {
		for _, member := range batch.Selection.Members {
			numbers = append(numbers, member.Number)
		}
	}
	return numbers
}
