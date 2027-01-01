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
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (s *Server) ChangeIssueStatus(w http.ResponseWriter, r *http.Request) {
	var input issuekit.StatusChangeInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteStatusChangeRefusal(w, r, err, []core.StatusChangeEntry{})
		return
	}
	s.changeIssueStatusFrom(w, r, input)
}

func (s *Server) changeIssueStatusFrom(w http.ResponseWriter, r *http.Request, input issuekit.StatusChangeInput) {
	none := []core.StatusChangeEntry{}
	writer, err := s.RequestWriter(r, input.Actor)
	if err != nil {
		s.WriteStatusChangeRefusal(w, r, err, none)
		return
	}
	change, err := issuekit.ParseStatusChange(input)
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
		conversationkit.PartialWriteRecipients(ctx)
	}
	run := &StatusChangeRun{
		Server: s.Server, Key: key, Change: change, Writer: writer, CallerName: StatusChangeCallerName(writer.Actor),
		Outliving: core.OutlivingTheClient(r), Resumed: resumed, pointed: resumed != nil,
		AdviceRoute: core.RouteName(r.Context()),
	}
	plan, err := s.planStatusChange(ctx, key, change, writer, resumed)
	if err == nil && change.Status == "done" && !change.DryRun {
		ctx = checkkit.WithCloseRequest(ctx)
	}
	reads := store.WithBackgroundPass(ctx)
	if err == nil && change.Status == "done" {
		err = run.readClosingChecks(reads, plan.Steps)
	}
	if err == nil && plan.Conflict != nil {
		err = plan.Conflict
	}
	if err == nil && !change.DryRun && change.Status == "done" && slices.ContainsFunc(plan.Steps, core.StatusChangeStep.Closes) {
		err = run.settleClosingChecks(reads, plan.Steps)
	}
	if err == nil && change.DryRun {
		s.WriteStatusChangeAnswer(w, r, plan.DryRunAnswer())
		return
	}
	var ran []core.StatusChangeEntry
	if err == nil {
		ran, err = run.steps(ctx, plan.Steps)
	}
	run.answer(w, r, ran, err)
}

type StatusChangePlan struct {
	Named    model.Issue             `json:"-" dispatch:"private"`
	Steps    []core.StatusChangeStep `json:"-" dispatch:"private"`
	reopens  []core.StatusChangeEntry
	Conflict *core.ParentStatusConflict `json:"-" dispatch:"private"`
}

func (plan StatusChangePlan) DryRunAnswer() core.StatusChangeAnswer {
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
	return core.StatusChangeAnswer{Issue: plan.Named, Changed: changed}
}

func (s *Server) planStatusChange(
	ctx context.Context, key string, change core.StatusChange, writer core.IssueWriter, resumed *core.StatusChangeRecovery,
) (StatusChangePlan, error) {
	issuekit.MarkDependencyWrite(ctx)
	pool, err := s.ReadyPool()
	if err != nil {
		return StatusChangePlan{}, err
	}
	read, err := issuekit.ReadStatusChange(ctx, pool, key, change)
	if err != nil {
		return StatusChangePlan{}, err
	}
	for range issuekit.ParentLockAttempts {
		plan, moved, err := s.planStatusChangeUnderLocks(ctx, key, change, writer, read, resumed)
		if err != nil || moved == nil {
			return plan, err
		}
		read = *moved
	}
	return StatusChangePlan{}, core.Errorf(apicode.ParentContended,
		"the issues that the status change of %s writes changed at each of %d attempts while this request waited to lock them, so nothing was applied: read the issue and retry",
		key, issuekit.ParentLockAttempts)
}

func (s *Server) planStatusChangeUnderLocks(
	ctx context.Context, key string, change core.StatusChange, writer core.IssueWriter, read core.StatusChangeRead, resumed *core.StatusChangeRecovery,
) (StatusChangePlan, *core.StatusChangeRead, error) {
	tx, err := s.Begin(ctx)
	if err != nil {
		return StatusChangePlan{}, nil, err
	}
	defer tx.Rollback(ctx)
	held := IssueWriteLocks(read.Steps(change))
	if err := LockIssueWriteOwners(ctx, tx, held); err != nil {
		return StatusChangePlan{}, nil, err
	}
	return s.PlanStatusChangeOn(ctx, tx, key, change, writer, held, resumed, nil)
}

func (s *Server) PlanStatusChangeOn(
	ctx context.Context, q core.Queryer, key string, change core.StatusChange, writer core.IssueWriter, held []string, resumed *core.StatusChangeRecovery, readViewer *model.Viewer,
) (StatusChangePlan, *core.StatusChangeRead, error) {
	named, err := s.LoadStatusChangeIssue(ctx, q, key, change, writer, resumed)
	if err != nil {
		return StatusChangePlan{}, nil, err
	}
	if named.ClosedAt != nil && change.Status == "done" && !resumed.Holds(key) {
		return StatusChangePlan{}, nil, core.Errorf(apicode.IssueClosed, "issue is closed")
	}
	again, err := issuekit.ReadStatusChange(ctx, q, key, change)
	if err != nil {
		return StatusChangePlan{}, nil, err
	}
	steps := slices.DeleteFunc(again.Steps(change), func(step core.StatusChangeStep) bool { return resumed.Holds(step.Key) })
	if !locksHeld(held, steps) {
		return StatusChangePlan{}, &again, nil
	}
	steps, writes, err := VisibleStatusChangeSteps(ctx, q, writer, again, steps)
	if err != nil {
		return StatusChangePlan{}, nil, err
	}
	if readViewer != nil && !access.SeesEveryRow(*readViewer) {
		for _, step := range steps {
			if step.Key != key && !readViewer.Reads(step.Project) {
				return StatusChangePlan{}, nil, core.ErrStepTargetUnreadable
			}
		}
	}
	plan, err := s.JudgeStatusChangePlan(ctx, q, named, change, writer, steps, writes, resumed)
	return plan, nil, err
}

func (s *Server) LoadStatusChangeIssue(
	ctx context.Context, q core.Queryer, key string, change core.StatusChange, writer core.IssueWriter, resumed *core.StatusChangeRecovery,
) (model.Issue, error) {
	if writer.CallerProject.Tied() {
		project, private, err := core.IssueProject(ctx, q, key)
		if err != nil {
			return model.Issue{}, err
		}
		if project == "" || !access.CredentialCovers(core.ListedCredential(ctx, writer.CallerProject), project, private) {
			return model.Issue{}, core.OutsideProjectScopeError(writer.CallerProject)
		}
	}
	named, err := issuekit.Of(s.Server).LoadIssue(ctx, q, key)
	if err != nil || change.ExpectedSeq == nil {
		return named, err
	}
	if resumed != nil {
		return named, resumed.Fence(*change.ExpectedSeq).RefuseForeignEvents(ctx, q, key)
	}
	if *change.ExpectedSeq != int64(named.LastSeq) {
		return model.Issue{}, core.ErrIssueChanged()
	}
	return named, nil
}

func VisibleStatusChangeSteps(
	ctx context.Context, q core.Queryer, writer core.IssueWriter, read core.StatusChangeRead, steps []core.StatusChangeStep,
) ([]core.StatusChangeStep, issuekit.IssueWritePlan, error) {
	callerProject := writer.CallerProject
	credential := core.ListedCredential(ctx, callerProject)
	viewer, _ := core.ViewerFrom(ctx)
	hides := core.ViewerHidesRows(ctx)
	var keys []string
	if callerProject.Tied() || hides {
		keys = read.Walked()
	} else {
		keys = make([]string, 0, len(steps))
		for _, step := range steps {
			keys = append(keys, step.Key)
		}
	}
	rows, err := issuekit.ReadIssueWriteRows(ctx, q, keys)
	if err != nil {
		return nil, issuekit.IssueWritePlan{}, err
	}
	var leftOut map[string]bool
	if callerProject.Tied() || hides {
		leftOut = read.LeftOut(func(key string) bool {
			row := rows[key]
			return callerProject.Tied() && !access.CredentialCovers(credential, row.Project, row.Private) ||
				hides && !slices.Contains(viewer.Sees, row.Project)
		})
	}
	writes := issuekit.IssueWritePlan{Steps: make([]core.IssueWriteStep, 0, len(steps))}
	planned := make([]core.StatusChangeStep, 0, len(steps))
	for _, step := range steps {
		if leftOut[step.Key] {
			continue
		}
		row := rows[step.Key]
		step.Title, step.Project, step.LastSeq, step.ProvenSessions = row.Title, row.Project, row.LastSeq, row.ProvenSessions
		planned = append(planned, step)
		writes.Steps = append(writes.Steps, step.IssueWriteStep)
	}
	return planned, writes, nil
}

func (s *Server) JudgeStatusChangePlan(
	ctx context.Context, q core.Queryer, named model.Issue, change core.StatusChange, writer core.IssueWriter,
	steps []core.StatusChangeStep, writes issuekit.IssueWritePlan, resumed *core.StatusChangeRecovery,
) (StatusChangePlan, error) {
	for _, step := range steps {
		if _, err := issuekit.Of(s.Server).AuthorizeManagementWrite(ctx, q, writer, step.IssueWriteStep, step.ProvenSessions, nil, false); err != nil {
			return StatusChangePlan{}, err
		}
	}
	var holds func(string) bool
	if change.DryRun {
		holds = func(string) bool { return true }
	} else if rule := s.Deps.ParentStatusRule; rule.On() {
		holds = rule.Holds
	}
	conflict, err := issuekit.ParentStatusConflictOf(ctx, q, writes, holds, writer.CallerProject)
	if err != nil {
		return StatusChangePlan{}, err
	}
	var reopens []core.StatusChangeEntry
	if rule := s.Deps.ParentStatusRule; named.ClosedAt != nil && change.Status != "done" && rule.On() && !resumed.Holds(named.Key) {
		var above []string
		if above, err = refs.IssueAncestors(ctx, q, named.Key); err != nil {
			return StatusChangePlan{}, err
		}
		if err = rule.RequireChildReopenAuthority(ctx, q, writer, named, above); err != nil {
			return StatusChangePlan{}, err
		}
		if change.DryRun {
			if reopens, err = previewReopenAbove(ctx, q, writer, rule, above); err != nil {
				return StatusChangePlan{}, err
			}
		}
	}
	return StatusChangePlan{Named: named, Steps: steps, reopens: reopens, Conflict: conflict}, nil
}

type StatusChangeRun struct {
	Server      *core.Server               `json:"-" dispatch:"private"`
	Key         string                     `json:"-" dispatch:"private"`
	AdviceRoute string                     `json:"-" dispatch:"private"`
	Change      core.StatusChange          `json:"-" dispatch:"private"`
	Writer      core.IssueWriter           `json:"-" dispatch:"private"`
	CallerName  string                     `json:"-" dispatch:"private"`
	Outliving   context.Context            `json:"-" dispatch:"private"`
	Resumed     *core.StatusChangeRecovery `json:"-" dispatch:"private"`
	pointed     bool
	named       issuekit.IssueWriteResult
	namedRan    bool
	Moved       []core.StatusChangeMove             `json:"-" dispatch:"private"`
	CloseReads  map[string]*checkkit.CloseCheckRead `json:"-" dispatch:"private"`
	closing     []string
	Settled     map[string]bool `json:"-" dispatch:"private"`
	counts      *checkkit.CloseWindowCounts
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
		group := len(ran) == 0 && len(run.closing) > 1
		if group {
			if err := run.confirmAgain(ctx); err != nil {
				return ran, err
			}
		}
		call := run.Call(step, fence, claim)
		if group && step.Closes() {
			call.Step.ReadClose = run.readAgainInGroup(step.Key)
		}
		written, err := issuekit.Of(s).WriteIssue(ctx, call)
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
		ran = append(ran, issuekit.AnsweredStatusChangeEntry(written.Issue, written.PreviousLastSeq))
		ran = written.ReopenedAbove.AppendEntries(ctx, ran, run.Writer.CallerProject, nil)
		if written.Moved != nil {
			run.Moved = append(run.Moved, *written.Moved)
		}
		run.pointed = run.pointed || claim != nil
		s.Hooks.RunAfterStatusChangeStep(ctx, index)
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
	r = r.WithContext(core.WithFenceRefusalSoFar(r.Context()))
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
	(&Server{Server: s}).WriteStatusChangeAnswer(w, r, core.StatusChangeAnswer{Issue: issue, Changed: changed})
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
		issuekit.Of(s).SweepClosedIssueAsks(run.Outliving, run.Key, run.named.Withdrawn, run.Writer.Actor)
	case run.Resumed.Closes(run.Key):
		withdrawn := make([]asks.Ask, 0, len(run.Resumed.Withdrawn))
		for _, id := range run.Resumed.Withdrawn {
			withdrawn = append(withdrawn, asks.Ask{ID: id})
		}
		issuekit.Of(s).SweepClosedIssueAsks(run.Outliving, run.Key, withdrawn, run.Writer.Actor)
	}
}

func movesLeftOutLine(count int) string {
	return fmt.Sprintf("- and %d more, each with a comment of its own", count)
}

func (run *StatusChangeRun) because(named string, options ...string) string {
	return fmt.Sprintf("because %s's status change of %s passed `%s`. %s",
		run.CallerName, named, strings.Join(options, "` and `"), issuekit.StatusChangeRuleSentence)
}

func (run *StatusChangeRun) NamedComment() string {
	var moves []core.StatusChangeMove
	if run.Resumed != nil {
		moves = append(moves, run.Resumed.Moved...)
	}
	moves = append(moves, run.Moved...)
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
	_, err := docs.UnderTransactionSchema(run.Outliving, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, run.finishUnderSchema(ctx, issue)
	})
	return err
}

func (run *StatusChangeRun) finishUnderSchema(ctx context.Context, issue model.Issue) error {
	s := run.Server
	body := run.NamedComment()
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
	if err := issuekit.LockPatchOwners(ctx, tx, run.Key); err != nil {
		return err
	}
	commented, stored, err := conversationkit.Of(s).QueueIssueComment(ctx, tx, writes, core.IssueOwner(run.Key), core.ParentStatusRuleActor, body)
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
	conversationkit.Of(s).StoreBodyDisplayTrees(ctx, run.Key, stored)
	return nil
}

func (run *StatusChangeRun) Call(step core.StatusChangeStep, fence *core.IssueWriteFence, claim *core.RequestKeyClaim) core.IssueWriteCall {
	call := core.IssueWriteCall{
		Writer:      run.Writer,
		Key:         step.Key,
		CloseRead:   run.settledRead(step.Key),
		Outliving:   run.Outliving,
		AdviceRoute: run.AdviceRoute,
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

func (run *StatusChangeRun) settledRead(key string) *checkkit.CloseCheckRead {
	if !run.Settled[key] {
		return nil
	}
	return run.CloseReads[key]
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
