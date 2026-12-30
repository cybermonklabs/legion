package issues

import (
	"context"

	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"unicode"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (s *Server) ChangeIssueStatus(w http.ResponseWriter, r *http.Request) {
	var input core.StatusChangeInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteStatusChangeRefusal(w, r, err, []core.StatusChangeEntry{})
		return
	}
	s.changeIssueStatusFrom(w, r, input)
}

func (s *Server) changeIssueStatusFrom(w http.ResponseWriter, r *http.Request, input core.StatusChangeInput) {
	none := []core.StatusChangeEntry{}
	writer, err := s.RequestWriter(r, input.Actor)
	if err != nil {
		s.WriteStatusChangeRefusal(w, r, err, none)
		return
	}
	change, err := core.ParseStatusChange(input)
	if err != nil {
		s.WriteStatusChangeRefusal(w, r, err, none)
		return
	}
	ctx, key := r.Context(), r.PathValue("key")
	resumed, err := s.resumedStatusChange(ctx)
	if err != nil {
		s.WriteStatusChangeRefusal(w, r, err, none)
		return
	}
	if resumed != nil {
		core.PartialWriteRecipients(ctx)
	}
	run := &StatusChangeRun{
		Server: s.Server, Key: key, Change: change, Writer: writer, CallerName: StatusChangeCallerName(writer.Actor),
		outliving: core.OutlivingTheClient(r), Resumed: resumed, pointed: resumed != nil,
		adviceRoute: core.RouteName(r.Context()),
	}
	plan, err := s.planStatusChange(ctx, key, change, writer, resumed)
	if err == nil && change.Status == "done" {
		err = run.readClosingChecks(ctx, plan.Steps)
	}
	if err == nil && plan.Conflict != nil {
		err = plan.Conflict
	}
	if err == nil && !change.DryRun && len(run.closeReads) != 0 {
		err = run.settleClosingChecks(ctx, plan.Steps)
	}
	if err == nil && change.DryRun {
		s.writeStatusChangeAnswer(w, r, plan.dryRunAnswer())
		return
	}
	var ran []core.StatusChangeEntry
	if err == nil {
		ran, err = run.steps(ctx, plan.Steps)
	}
	run.answer(w, r, ran, err)
}

type statusChangePlan struct {
	named    model.Issue
	Steps    []core.StatusChangeStep `json:"-" dispatch:"private"`
	reopens  []core.StatusChangeEntry
	Conflict *core.ParentStatusConflict `json:"-" dispatch:"private"`
}

func (plan statusChangePlan) dryRunAnswer() core.StatusChangeAnswer {
	changed := make([]core.StatusChangeEntry, 0, len(plan.Steps)+len(plan.reopens))
	for _, step := range plan.Steps {
		entry := core.StatusChangeEntry{Key: step.Key, Status: step.StatusBefore, Parent: step.ParentBefore, PreviousLastSeq: step.LastSeq}
		if step.StatusAfter != nil {
			entry.Status = *step.StatusAfter
		}
		if step.Reparent {
			entry.Parent = step.ParentAfter
		}
		changed = append(changed, entry)
	}
	changed = append(changed, plan.reopens...)
	return core.StatusChangeAnswer{Issue: plan.named, Changed: changed}
}

func (s *Server) planStatusChange(
	ctx context.Context, key string, change core.StatusChange, writer core.IssueWriter, resumed *core.StatusChangeRecovery,
) (statusChangePlan, error) {
	pool, err := s.ReadyPool()
	if err != nil {
		return statusChangePlan{}, err
	}
	read, err := core.ReadStatusChange(ctx, pool, key, change)
	if err != nil {
		return statusChangePlan{}, err
	}
	for range core.ParentLockAttempts {
		plan, moved, err := s.planStatusChangeUnderLocks(ctx, key, change, writer, read, resumed)
		if err != nil || moved == nil {
			return plan, err
		}
		read = *moved
	}
	return statusChangePlan{}, core.Errorf(apicode.ParentContended,
		"the issues that the status change of %s writes changed at each of %d attempts while this request waited to lock them, so nothing was applied: read the issue and retry",
		key, core.ParentLockAttempts)
}

func (s *Server) planStatusChangeUnderLocks(
	ctx context.Context, key string, change core.StatusChange, writer core.IssueWriter, read core.StatusChangeRead, resumed *core.StatusChangeRecovery,
) (statusChangePlan, *core.StatusChangeRead, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	defer tx.Rollback(ctx)
	held := IssueWriteLocks(read.Steps(change))
	if err := lockIssueWriteOwners(ctx, tx, held); err != nil {
		return statusChangePlan{}, nil, err
	}
	return s.PlanStatusChangeOn(ctx, tx, key, change, writer, held, resumed, nil)
}

func (s *Server) PlanStatusChangeOn(
	ctx context.Context, q core.Queryer, key string, change core.StatusChange, writer core.IssueWriter, held []string, resumed *core.StatusChangeRecovery, readViewer *model.Viewer,
) (statusChangePlan, *core.StatusChangeRead, error) {
	// The route's pre-handler check (withinProjectScope) read the project of the issue the path
	callerProject := writer.CallerProject
	var credential access.Credential
	if callerProject != "" {
		credential = core.ListedCredential(ctx, callerProject)
		project, private, err := core.IssueProject(ctx, q, key)
		if err != nil {
			return statusChangePlan{}, nil, err
		}
		if project == "" || !access.CredentialCovers(credential, project, private) {
			return statusChangePlan{}, nil, core.OutsideProjectScopeError(callerProject)
		}
	}
	named, err := s.LoadIssue(ctx, q, key)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	if change.ExpectedSeq != nil {
		if resumed != nil {
			if err := resumed.Fence(*change.ExpectedSeq).RefuseForeignEvents(ctx, q, key); err != nil {
				return statusChangePlan{}, nil, err
			}
		} else if *change.ExpectedSeq != int64(named.LastSeq) {
			return statusChangePlan{}, nil, core.ErrIssueChanged()
		}
	}
	if named.ClosedAt != nil && change.Status == "done" && !resumed.Holds(key) {
		return statusChangePlan{}, nil, core.Errorf(apicode.IssueClosed, "issue is closed")
	}
	again, err := core.ReadStatusChange(ctx, q, key, change)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	steps := slices.DeleteFunc(again.Steps(change), func(step core.StatusChangeStep) bool { return resumed.Holds(step.Key) })
	if !locksHeld(held, steps) {
		return statusChangePlan{}, &again, nil
	}
	viewer, _ := core.ViewerFrom(ctx)
	hides := core.ViewerHidesRows(ctx)
	var keys []string
	if callerProject != "" || hides {
		keys = again.Walked()
	} else {
		keys = make([]string, 0, len(steps))
		for _, step := range steps {
			keys = append(keys, step.Key)
		}
	}
	rows, err := core.ReadIssueWriteRows(ctx, q, keys)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	var leftOut map[string]bool
	if callerProject != "" || hides {
		leftOut = again.LeftOut(func(key string) bool {
			row := rows[key]
			return callerProject != "" && !access.CredentialCovers(credential, row.Project, row.Private) ||
				hides && !slices.Contains(viewer.Sees, row.Project)
		})
	}
	writes := core.IssueWritePlan{Steps: make([]core.IssueWriteStep, 0, len(steps))}
	planned := steps[:0]
	for _, step := range steps {
		if leftOut[step.Key] {
			continue
		}
		row := rows[step.Key]
		step.Title, step.Project, step.LastSeq = row.Title, row.Project, row.LastSeq
		planned = append(planned, step)
		writes.Steps = append(writes.Steps, step.IssueWriteStep)
	}
	steps = planned
	if readViewer != nil && !access.SeesEveryRow(*readViewer) {
		for _, write := range writes.Steps {
			if write.Key != key && !core.ViewerReads(*readViewer, write.Project) {
				return statusChangePlan{}, nil, core.ErrStepTargetUnreadable
			}
		}
	}
	for _, write := range writes.Steps {
		if _, err := s.AuthorizeManagementWrite(ctx, q, writer, write, rows[write.Key].ProvenSessions, nil, false); err != nil {
			return statusChangePlan{}, nil, err
		}
	}
	var holds func(string) bool
	if change.DryRun {
		holds = func(string) bool { return true }
	} else if rule := s.Deps.ParentStatusRule; rule.On() {
		holds = rule.Holds
	}
	conflict, err := core.ParentStatusConflictOf(ctx, q, writes, holds, writer.CallerProject)
	if err != nil {
		return statusChangePlan{}, nil, err
	}
	var reopens []core.StatusChangeEntry
	if rule := s.Deps.ParentStatusRule; named.ClosedAt != nil && change.Status != "done" && rule.On() && !resumed.Holds(key) {
		var above []string
		if above, err = refs.IssueAncestors(ctx, q, named.Key); err != nil {
			return statusChangePlan{}, nil, err
		}
		if err = rule.RequireChildReopenAuthority(ctx, q, writer, named, above); err != nil {
			return statusChangePlan{}, nil, err
		}
		if change.DryRun {
			if reopens, err = previewReopenAbove(ctx, q, writer, rule, above); err != nil {
				return statusChangePlan{}, nil, err
			}
		}
	}
	return statusChangePlan{named: named, Steps: steps, reopens: reopens, Conflict: conflict}, nil, nil
}

type StatusChangeRun struct {
	Server      *core.Server `json:"-" dispatch:"private"`
	Key         string       `json:"-" dispatch:"private"`
	adviceRoute string
	Change      core.StatusChange `json:"-" dispatch:"private"`
	Writer      core.IssueWriter  `json:"-" dispatch:"private"`
	CallerName  string            `json:"-" dispatch:"private"`
	outliving   context.Context
	Resumed     *core.StatusChangeRecovery `json:"-" dispatch:"private"`
	pointed     bool
	named       core.IssueWriteResult
	namedRan    bool
	moved       []core.StatusChangeMove
	closeReads  map[string]*core.CloseCheckRead
}

func (run *StatusChangeRun) steps(ctx context.Context, steps []core.StatusChangeStep) ([]core.StatusChangeEntry, error) {
	s := run.Server
	ran := []core.StatusChangeEntry{}
	var fence *core.IssueWriteFence
	if run.Change.ExpectedSeq != nil {
		fence = run.Resumed.Fence(*run.Change.ExpectedSeq)
	}
	var claim *core.RequestKeyClaim
	if held, keyed := ctx.Value(core.RequestKeyClaimKey{}).(core.RequestKeyClaim); keyed {
		claim = &held
	}
	for index, step := range steps {
		written, err := s.WriteIssue(ctx, run.Call(step, fence, claim))
		if err != nil {
			return ran, err
		}
		if step.Key == run.Key {
			run.named, run.namedRan = written, true
		}
		if !written.Wrote {
			continue
		}
		if fence != nil {
			for _, id := range written.NamedEvents {
				fence.Own[id] = true
			}
		}
		ran = append(ran, core.AnsweredStatusChangeEntry(written.Issue, written.PreviousLastSeq))
		ran = written.ReopenedAbove.AppendEntries(ctx, ran, run.Writer.CallerProject, nil)
		if written.Moved != nil {
			run.moved = append(run.moved, *written.Moved)
		}
		run.pointed = run.pointed || claim != nil
		if s.StatusChangeAfterStep != nil {
			s.StatusChangeAfterStep(ctx, index)
		}
	}
	return ran, nil
}

func (run *StatusChangeRun) answer(w http.ResponseWriter, r *http.Request, ran []core.StatusChangeEntry, err error) {
	s := run.Server
	var issue model.Issue
	if err == nil {
		issue, err = run.namedIssue()
	}
	if err == nil {
		err = run.finish(issue)
	}
	if !errors.Is(err, core.ErrRequestKeyTakenOver) {
		run.sweep()
	}
	changed := []core.StatusChangeEntry{}
	if run.Resumed != nil {
		changed = append(changed, run.Resumed.Changed...)
	}
	changed = append(changed, ran...)
	if err != nil {
		(&Server{Server: s}).WriteStatusChangeRefusal(w, r, err, changed)
		return
	}
	(&Server{Server: s}).writeStatusChangeAnswer(w, r, core.StatusChangeAnswer{Issue: issue, Changed: changed})
}

func (run *StatusChangeRun) namedIssue() (model.Issue, error) {
	if run.namedRan {
		return run.named.Issue, nil
	}
	if run.Resumed != nil {
		for _, entry := range run.Resumed.Changed {
			if entry.Key == run.Key && entry.Issue != nil {
				return *entry.Issue, nil
			}
		}
	}
	return model.Issue{}, fmt.Errorf("the status change of %s ran no step of it, and its recovery point holds no entry of that step with its issue", run.Key)
}

func (run *StatusChangeRun) sweep() {
	s := run.Server
	switch {
	case run.named.Closed:
		s.SweepClosedIssueAsks(run.outliving, run.Key, run.named.Withdrawn, run.Writer.Actor)
	case run.Resumed.Closes(run.Key):
		withdrawn := make([]model.Ask, 0, len(run.Resumed.Withdrawn))
		for _, id := range run.Resumed.Withdrawn {
			withdrawn = append(withdrawn, model.Ask{ID: id})
		}
		s.SweepClosedIssueAsks(run.outliving, run.Key, withdrawn, run.Writer.Actor)
	}
}

func movesLeftOutLine(count int) string {
	return fmt.Sprintf("- and %d more, each with a comment of its own", count)
}

func (run *StatusChangeRun) because(named string, options ...string) string {
	return fmt.Sprintf("because %s's status change of %s passed `%s`. %s",
		run.CallerName, named, strings.Join(options, "` and `"), core.StatusChangeRuleSentence)
}

func (run *StatusChangeRun) namedComment() string {
	var moves []core.StatusChangeMove
	if run.Resumed != nil {
		moves = append(moves, run.Resumed.Moved...)
	}
	moves = append(moves, run.moved...)
	if len(moves) == 0 {
		return ""
	}
	var options []string
	for _, move := range moves {
		if !slices.Contains(options, move.Option) {
			options = append(options, move.Option)
		}
	}
	room := text.Units16("\n" + movesLeftOutLine(len(moves)))
	var lines strings.Builder
	units, left := 0, 0
	for index, move := range moves {
		line := "\n" + move.Line(run.Key)
		bound := contracts.DispatchBlockUnits
		if index < len(moves)-1 {
			bound -= room
		}
		if units += text.Units16(line); units > bound {
			left = len(moves) - index
			break
		}
		lines.WriteString(line)
	}
	if left > 0 {
		lines.WriteString("\n" + movesLeftOutLine(left))
	}
	return "Dispatch changed the issues below, " + run.because(run.Key, options...) + "\n" + lines.String()
}

func (run *StatusChangeRun) finish(issue model.Issue) error {
	s, ctx := run.Server, run.outliving
	body := run.namedComment()
	if body == "" && !run.pointed {
		return nil
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if body == "" {
		if err := markStatusChangeFinished(ctx, tx, issue); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	writes := writequeue.New(tx, writequeue.Hooks{})
	if err := core.LockPatchOwners(ctx, tx, run.Key); err != nil {
		return err
	}
	commented, stored, err := s.QueueIssueComment(ctx, tx, writes, core.IssueOwner(run.Key), core.ParentStatusRuleActor, body)
	if err != nil {
		return err
	}
	if run.pointed {
		if err := markStatusChangeFinished(ctx, tx, issue); err != nil {
			return err
		}
	}
	if err := writes.Commit(ctx); err != nil {
		return err
	}
	s.Publish(ctx, core.AppendedEvents(commented)...)
	s.StoreBodyDisplayTrees(ctx, run.Key, stored)
	return nil
}

func (run *StatusChangeRun) Call(step core.StatusChangeStep, fence *core.IssueWriteFence, claim *core.RequestKeyClaim) core.IssueWriteCall {
	call := core.IssueWriteCall{
		Writer:      run.Writer,
		Key:         step.Key,
		CloseRead:   run.closeReads[step.Key],
		Outliving:   run.outliving,
		AdviceRoute: run.adviceRoute,
		Step: &core.IssueWriteCallStep{
			Named: run.Key, Fence: fence, Claim: claim, SweepsLater: step.Key == run.Key,
		},
	}
	if step.Reparent {
		call.UnlinkFrom(run.Key)
	} else {
		status := *step.StatusAfter
		call.Fields.Status = &status
	}
	if step.Option == "" {
		return call
	}
	call.Comment = &core.IssueComment{Author: core.ParentStatusRuleActor}
	named := core.IssueBelowForComment(core.LegionProjectOf(step.Key), run.Key)
	status := run.Change.Status
	because := run.because(named, step.Option)
	call.Step.Moved = func(before model.Issue) core.StatusChangeMove {
		move := core.StatusChangeMove{Key: step.Key, Option: step.Option}
		if !step.Reparent {
			move.From, move.To = before.Status, *step.StatusAfter
		}
		return move
	}
	switch step.Option {
	case core.OptionIncludeChildren:
		call.Step.Leaves = func(_ context.Context, _ core.Queryer, before model.Issue) (bool, error) {
			return core.StatusGroup(before.Status) == core.GroupDone || core.StatusGroup(before.Status) == core.StatusGroup(status), nil
		}
		call.Comment.Words = func(before model.Issue) string {
			return fmt.Sprintf("Dispatch moved this issue from `%s` to `%s` with %s, %s", before.Status, status, named, because)
		}
	case core.OptionUnlinkChildren:
		call.Comment.Words = func(model.Issue) string {
			return fmt.Sprintf("Dispatch removed this issue from %s, %s", named, because)
		}
	}
	return call
}

func StatusChangeCallerName(actor model.Actor) string {
	switch {
	case actor.Kind == "user":
		return actor.ID
	case actor.Owner != nil:
		return *actor.Owner
	case actor.Service != nil:
		return *actor.Service
	case actor.Proven:
		return actor.ID
	}
	return claimedSessionName(actor.ID)
}

const claimedSessionNameMax = 64

func claimedSessionName(id string) string {
	quoted := strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '`' || unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp, unicode.Variation_Selector, unicode.Other_Default_Ignorable_Code_Point) {
			return -1
		}
		return r
	}, id))
	quoted = strings.TrimSpace(text.HeadRunes(quoted, claimedSessionNameMax))
	if quoted == "" {
		return "a session"
	}
	return "`" + quoted + "`"
}
