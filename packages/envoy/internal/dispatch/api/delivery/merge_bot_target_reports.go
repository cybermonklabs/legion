package delivery

import (
	"context"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/keyset"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type mergeBotTargetReportsQuery struct {
	Repo   string `query:"repo" required:"true"`
	Commit string `query:"commit" required:"true"`
}

type mergeBotTargetReportsV2 struct {
	Batches []mergebot.BuildTargetReportBatch `json:"batches" nullable:"false"`
}

func (s *Server) getMergeBotTargetReports(w http.ResponseWriter, r *http.Request) {
	q := core.V2Query[mergeBotTargetReportsQuery](r)
	repo, err := s.mergeBotTargetReportsRepo(q.Repo, q.Commit)
	if err != nil {
		s.WriteHandlerError(w, r, err)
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
	viewer, err := s.ViewerAt(r.Context(), caller)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	batches, err := s.Deps.MergeBot.TargetReportBatches(r.Context(), repo, q.Commit)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := blankMergeBotTargetReports(r.Context(), s.Deps.Store.Pool, s.Deps.MergeBot, viewer, repo, batches); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, mergeBotTargetReportsV2{Batches: batches})
}

func (s *Server) mergeBotTargetReportsRepo(rawRepo, commit string) (string, error) {
	owner, name, err := checkkit.ParseSourceRepo(rawRepo)
	switch {
	case err != nil:
		return "", apicode.Refuse(apicode.InvalidRepository, `repo must name a repository "owner/name" (got %q)`, rawRepo)
	case !commitid.Valid(commit):
		return "", apicode.Refuse(apicode.InvalidQuery, "commit is the staging commit: %s", commitid.Words)
	case s.Deps.MergeBot == nil:
		return "", apicode.Refuse(apicode.FeatureOff, "this Dispatch holds no merge bot records")
	}
	return owner + "/" + name, nil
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

// mergeBotTargetReportPlace reads the push that the batch's run names, which mergebot.BuildTargetRun wrote.
func mergeBotTargetReportPlace(batch mergebot.BuildTargetReportBatch) keyset.Place {
	staging, number, _ := strings.Cut(batch.Run, "/")
	id, _ := uuid.Parse(staging)
	push, _ := strconv.ParseInt(number, 10, 64)
	return keyset.Place{keyset.UUIDValue(id), keyset.IntegerValue(push)}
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
