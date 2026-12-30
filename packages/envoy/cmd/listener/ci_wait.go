package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	checkWaitCleanupTimeout = time.Second
	checkWaitInactive       = time.Minute
)

var (
	errCheckWaitRepository = errors.New("repository is outside the caller's projects")
	errCheckWaitCredential = errors.New("Envoy credentials expired while waiting")
	errCheckWaitLost       = errors.New("check subscription lost")
)

func checkWaitHandler(d *listenerDeps, logger *logging.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		wait := listenerwire.CheckWaitQuery(r.URL.Query())
		if !wait.Valid() {
			writeJSONError(w, http.StatusBadRequest, "wait needs a repository, pull request number, full head SHA and timeout up to 24h")
			return
		}
		owner, repo, _ := strings.Cut(wait.Repo, "/")
		subject := contracts.GithubSubject(owner, repo, "pr."+wait.PR+".checks")
		now := time.Now()
		waitUntil := now.Add(wait.Timeout)
		if !wait.Deadline.IsZero() && wait.Deadline.Before(waitUntil) {
			waitUntil = wait.Deadline
		}
		if !waitUntil.After(now) {
			writeJSONError(w, http.StatusRequestTimeout, "no matching settlement before the deadline")
			return
		}
		ctx, cancel := context.WithDeadline(r.Context(), waitUntil)
		defer cancel()
		if d.checkWaitShutdown != nil {
			var cancelShutdown context.CancelCauseFunc
			ctx, cancelShutdown = context.WithCancelCause(ctx)
			defer cancelShutdown(nil)
			stop := context.AfterFunc(d.checkWaitShutdown, func() { cancelShutdown(errCheckWaitLost) })
			defer stop()
			if d.checkWaitShutdown.Err() != nil {
				cancelShutdown(errCheckWaitLost)
			}
		}
		if expires, proved := verifiedCredentialExpires(r); proved && !expires.IsZero() {
			var cancelCredential context.CancelFunc
			ctx, cancelCredential = context.WithDeadlineCause(ctx, expires, errCheckWaitCredential)
			defer cancelCredential()
		}
		deadline, _ := ctx.Deadline()
		if err := http.NewResponseController(w).SetWriteDeadline(deadline.Add(checkWaitCleanupTimeout + time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			writeJSONError(w, http.StatusServiceUnavailable, "check subscription could not set its write deadline")
			return
		}
		authorized := func() error {
			projects, edge := heldProjects(r)
			if !edge {
				return nil
			}
			if d.repositories == nil {
				return errRepositoriesUnknown
			}
			return waitForCheckAuthorization(ctx, func() error {
				repositories, err := d.repositories.readFresh(ctx, projects)
				if err == nil && !repositoryNamed(repositories, owner, repo) {
					return errCheckWaitRepository
				}
				return err
			})
		}
		var payload string
		err := authorized()
		if err == nil {
			var cleanup func()
			payload, cleanup, err = waitForCheckSettlement(ctx, d.client, subject, wait)
			if cleanup != nil {
				defer func() {
					if r.Context().Err() == nil {
						_ = http.NewResponseController(w).Flush()
					}
					cleanup()
				}()
			}
		}
		if err == nil {
			err = authorized()
		}
		if err == nil {
			err = revalidateCheckWaitCredential(r.WithContext(ctx))
		}
		switch {
		case r.Context().Err() != nil:
			return
		case errors.Is(context.Cause(ctx), errCheckWaitCredential):
			writeJSON(w, http.StatusUnauthorized, listenerwire.APIError{
				Code:  listenerwire.CheckWaitCredentialExpired,
				Error: errCheckWaitCredential.Error(),
			})
		case errors.Is(err, errCheckWaitCredentialRefused):
			writeJSONError(w, http.StatusUnauthorized, "Envoy credential no longer authorizes this wait")
		case errors.Is(context.Cause(ctx), errCheckWaitLost):
			writeJSONError(w, http.StatusServiceUnavailable, "check subscription unavailable")
		case (errors.Is(ctx.Err(), context.DeadlineExceeded) || !time.Now().Before(waitUntil)) && !errors.Is(err, errCheckWaitLost):
			writeJSONError(w, http.StatusRequestTimeout, "no matching settlement before the deadline")
		case errors.Is(err, errCheckWaitRepository):
			writeJSONError(w, http.StatusForbidden, err.Error())
		case err != nil:
			logger.Warn("check wait could not read a settlement", slog.String("error", err.Error()))
			writeJSONError(w, http.StatusServiceUnavailable, "check subscription unavailable")
		default:
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			_, _ = w.Write([]byte(payload))
		}
	}
}

func waitForCheckAuthorization(ctx context.Context, check func() error) error {
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	checked := make(chan error, 1)
	go func() {
		if ctx.Err() == nil {
			checked <- check()
		}
	}()
	select {
	case err := <-checked:
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}
		return err
	case <-ctx.Done():
		return context.Cause(ctx)
	}
}

func waitForCheckSettlement(ctx context.Context, client *bus.Client, subject string, wait listenerwire.CheckWait) (_ string, cleanup func(), err error) {
	if ctx.Err() != nil {
		return "", nil, context.Cause(ctx)
	}
	deadline, _ := ctx.Deadline()
	if client == nil {
		return "", nil, errCheckWaitLost
	}
	setup, stopSetup := context.WithTimeout(ctx, bus.RequestTimeout)
	defer stopSetup()
	name := "ci-wait-" + id.New()
	cleanup = func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), checkWaitCleanupTimeout)
		defer cancel()
		_ = client.DeleteNotificationConsumer(cleanup, name)
	}
	defer func() {
		switch {
		case err == nil:
			cleanup()
			cleanup = nil
		case !errors.Is(err, ctx.Err()):
			err = fmt.Errorf("%w: %w", errCheckWaitLost, err)
		}
	}()
	pull, err := client.CreateNotificationPull(setup, jetstream.ConsumerConfig{
		Name:              name,
		FilterSubject:     subject,
		DeliverPolicy:     jetstream.DeliverAllPolicy,
		AckPolicy:         jetstream.AckNonePolicy,
		MemoryStorage:     true,
		InactiveThreshold: checkWaitInactive,
	})
	if err != nil {
		return "", cleanup, err
	}
	err = pull.CheckInfo(setup)
	stopSetup()
	if err != nil {
		return "", cleanup, err
	}
	var latest checkWaitResult
	for ctx.Err() == nil {
		msg, err := pull.Next(ctx, time.Until(deadline)+time.Second)
		if err != nil {
			return "", cleanup, err
		}
		latest.observe(msg, subject, wait)
		meta, err := msg.Metadata()
		if err != nil {
			return "", cleanup, err
		}
		if meta.NumPending == 0 && latest.payload != "" {
			if latest.merged {
				encoded, err := json.Marshal(mergedCheckWaitReply{
					Summary: latest.summary,
					Merged:  true,
					BaseSettlement: checkWaitRecordVersion{
						Generation: latest.summary.Generation,
						Snapshot:   latest.summary.Snapshot,
					},
				})
				if err != nil {
					return "", cleanup, err
				}
				if len(encoded) > listenerwire.CheckWaitMaxPayload {
					return "", cleanup, errors.New("merged check settlement exceeds the response limit")
				}
				return string(encoded), cleanup, nil
			}
			return latest.payload, cleanup, nil
		}
	}
	return "", cleanup, ctx.Err()
}

type checkWaitResult struct {
	payload    string
	summary    cistore.Summary
	generation uint64
	attemptIDs map[string]int64
	merged     bool
}

type checkWaitRecordVersion struct {
	Generation uint64 `json:"generation"`
	Snapshot   string `json:"snapshot"`
}

type mergedCheckWaitReply struct {
	cistore.Summary
	Generation     *uint64                `json:"generation,omitempty"`
	Snapshot       *string                `json:"snapshot,omitempty"`
	Merged         bool                   `json:"merged"`
	BaseSettlement checkWaitRecordVersion `json:"base_settlement"`
}

func (latest *checkWaitResult) observe(msg *nats.Msg, subject string, wait listenerwire.CheckWait) {
	var envelope contracts.Envelope
	if msg.Subject != subject || json.Unmarshal(msg.Data, &envelope) != nil || envelope.Source != "github" || envelope.Topic != subject {
		return
	}
	settlement, match := wait.Match([]byte(envelope.Payload))
	if !match {
		return
	}
	var summary cistore.Summary
	if json.Unmarshal([]byte(envelope.Payload), &summary) != nil {
		return
	}
	order := cievidence.CompareAttemptIDs(latest.attemptIDs, settlement.CheckRuns, func(run listenerwire.CheckWaitRun) (string, int64) {
		return run.Name, run.ID
	})
	if order == cievidence.AttemptSetOlder || (order == cievidence.AttemptSetEqual && settlement.Generation <= latest.generation) {
		latest.merged = mergeCheckWaitEvidence(&latest.summary, latest.summary, summary) || latest.merged
		return
	}
	if latest.payload != "" {
		preferred := summary
		primaryChanged := mergeCheckWaitSummary(latest.summary, &summary)
		latest.merged = mergeCheckWaitEvidence(&summary, preferred, latest.summary) || primaryChanged
	}
	latest.payload = envelope.Payload
	latest.summary = summary
	latest.generation = settlement.Generation
	if latest.attemptIDs == nil {
		latest.attemptIDs = make(map[string]int64, len(settlement.CheckRuns))
	}
	for _, run := range settlement.CheckRuns {
		latest.attemptIDs[run.Name] = max(latest.attemptIDs[run.Name], run.ID)
	}
}

func mergeCheckWaitSummary(held cistore.Summary, incoming *cistore.Summary) bool {
	reported := make(map[string]uint64, len(incoming.CheckRuns))
	for _, group := range []cistore.StatusGroup{incoming.Failed, incoming.Passed, incoming.Cancelled, incoming.Skipped} {
		for _, name := range group.Checks {
			reported[name] = 0
		}
	}
	for _, run := range incoming.CheckRuns {
		reported[run.Name] = run.ID
	}
	retain := make(map[string]bool)
	for _, group := range []cistore.StatusGroup{held.Failed, held.Passed, held.Cancelled, held.Skipped} {
		for _, name := range group.Checks {
			if _, exists := reported[name]; !exists {
				retain[name] = true
			}
		}
	}
	for _, run := range held.CheckRuns {
		if run.ID > reported[run.Name] {
			retain[run.Name] = true
		}
	}
	if len(retain) == 0 {
		return false
	}
	mergeGroup := func(previous, next cistore.StatusGroup) cistore.StatusGroup {
		checks := mergeCheckWaitEntries(previous.Checks, next.Checks, retain, func(name string) string { return name })
		return cistore.StatusGroup{Count: len(checks), Checks: checks}
	}
	incoming.CheckRuns = mergeCheckWaitEntries(held.CheckRuns, incoming.CheckRuns, retain, func(run cistore.CheckRunRef) string { return run.Name })
	incoming.FailingChecks = mergeCheckWaitEntries(held.FailingChecks, incoming.FailingChecks, retain, func(check cistore.FailingCheck) string { return check.Name })
	incoming.Failed = mergeGroup(held.Failed, incoming.Failed)
	incoming.Passed = mergeGroup(held.Passed, incoming.Passed)
	incoming.Cancelled = mergeGroup(held.Cancelled, incoming.Cancelled)
	incoming.Skipped = mergeGroup(held.Skipped, incoming.Skipped)
	return true
}

func mergeCheckWaitEvidence(reply *cistore.Summary, preferred, other cistore.Summary) bool {
	appRuns := mergeCheckWaitAppRuns(reply.CheckRuns, preferred, other)
	concluded := mergeCheckWaitConcluded(reply.CheckRuns, preferred, other)
	statusChanged := mergeCheckWaitStatuses(other.Statuses, &reply.Statuses)
	changed := statusChanged || !slices.Equal(reply.CheckRunsByApp, appRuns) || !slices.Equal(reply.ConcludedRuns, concluded)
	reply.CheckRunsByApp = appRuns
	reply.ConcludedRuns = concluded
	return changed
}

func mergeCheckWaitAppRuns(primary []cistore.CheckRunRef, preferred, other cistore.Summary) []cistore.CheckRunRef {
	runsOf := func(summary cistore.Summary) []cistore.CheckRunRef {
		if len(summary.CheckRunsByApp) != 0 {
			return summary.CheckRunsByApp
		}
		return summary.CheckRuns
	}
	sets := [][]cistore.CheckRunRef{runsOf(preferred), runsOf(other)}
	appOf := make(map[uint64]uint64)
	for _, runs := range sets {
		for _, run := range runs {
			if run.AppID != 0 && appOf[run.ID] == 0 {
				appOf[run.ID] = run.AppID
			}
		}
	}
	primaryIDs := make(map[string]uint64, len(primary))
	for _, run := range primary {
		primaryIDs[run.Name] = run.ID
	}
	preferredIDs := make(map[string]uint64, len(preferred.CheckRuns))
	for _, run := range preferred.CheckRuns {
		preferredIDs[run.Name] = run.ID
	}
	preferredGroups := checkWaitReportedGroups(preferred)
	type key struct {
		name string
		app  uint64
	}
	latest := make(map[key]cistore.CheckRunRef)
	for _, runs := range sets {
		for _, run := range runs {
			if run.AppID == 0 {
				run.AppID = appOf[run.ID]
			}
			if run.AppID == 0 && primaryIDs[run.Name] != run.ID {
				continue
			}
			k := key{run.Name, run.AppID}
			held := latest[k]
			if run.ID > held.ID {
				latest[k] = run
			} else if run.ID != 0 && run.ID == held.ID && held.Conclusion == "" && run.Conclusion != "" {
				group := preferredGroups[run.Name]
				if preferredIDs[run.Name] == run.ID && group != "" && group != checkWaitConclusionGroup(cievidence.Conclusion(run.Conclusion)) {
					continue
				}
				held.Conclusion = run.Conclusion
				latest[k] = held
			}
		}
	}
	merged := slices.Collect(maps.Values(latest))
	slices.SortFunc(merged, func(a, b cistore.CheckRunRef) int {
		return cmp.Or(strings.Compare(a.Name, b.Name), cmp.Compare(a.AppID, b.AppID))
	})
	if slices.Equal(merged, primary) {
		return nil
	}
	return merged
}

func mergeCheckWaitConcluded(primary []cistore.CheckRunRef, preferred, other cistore.Summary) []cistore.ConcludedRunRef {
	skipped := make(map[string]uint64)
	for _, run := range primary {
		if cievidence.Conclusion(run.Conclusion).RanNothing() {
			skipped[run.Name] = run.ID
		}
	}
	if len(skipped) == 0 {
		return nil
	}
	latest := make(map[string]cistore.ConcludedRunRef, len(skipped))
	keep := func(run cistore.ConcludedRunRef) {
		if run.ID < skipped[run.Name] && run.ID > latest[run.Name].ID {
			latest[run.Name] = run
		}
	}
	for _, settlement := range []cistore.Summary{preferred, other} {
		for _, run := range settlement.ConcludedRuns {
			keep(run)
		}
		groups := checkWaitReportedGroups(settlement)
		for _, run := range settlement.CheckRuns {
			conclusion := cievidence.Conclusion(run.Conclusion)
			if conclusion.RanNothing() {
				continue
			}
			group := checkWaitConclusionGroup(conclusion)
			if conclusion == "" && groups[run.Name] != "skipped" {
				group = groups[run.Name]
			}
			if group == "" {
				continue
			}
			keep(cistore.ConcludedRunRef{Name: run.Name, ID: run.ID, Conclusion: run.Conclusion, Group: group})
		}
	}
	return slices.SortedFunc(maps.Values(latest), func(a, b cistore.ConcludedRunRef) int { return strings.Compare(a.Name, b.Name) })
}

func checkWaitReportedGroups(summary cistore.Summary) map[string]string {
	groups := make(map[string]string)
	for _, group := range []struct {
		name   string
		checks []string
	}{
		{"passed", summary.Passed.Checks},
		{"skipped", summary.Skipped.Checks},
		{"cancelled", summary.Cancelled.Checks},
		{"failed", summary.Failed.Checks},
	} {
		for _, check := range group.checks {
			groups[check] = group.name
		}
	}
	return groups
}

func checkWaitConclusionGroup(conclusion cievidence.Conclusion) string {
	switch conclusion.Class() {
	case cievidence.ClassPass:
		return "passed"
	case cievidence.ClassCancelled:
		return "cancelled"
	case cievidence.ClassNoResult:
		return "skipped"
	case cievidence.ClassFail:
		return "failed"
	default:
		return ""
	}
}

func mergeCheckWaitEntries[T any](held, incoming []T, retain map[string]bool, name func(T) string) []T {
	merged := make([]T, 0, len(incoming))
	for _, entry := range incoming {
		if !retain[name(entry)] {
			merged = append(merged, entry)
		}
	}
	for _, entry := range held {
		if retain[name(entry)] {
			merged = append(merged, entry)
		}
	}
	slices.SortStableFunc(merged, func(a, b T) int { return strings.Compare(name(a), name(b)) })
	return merged
}

func mergeCheckWaitStatuses(held []cistore.StatusRef, incoming *[]cistore.StatusRef) bool {
	current := make(map[string]cistore.StatusRef, len(*incoming))
	for _, status := range *incoming {
		current[status.Context] = status
	}
	changed := false
	for _, status := range held {
		next, found := current[status.Context]
		heldAt, _ := time.Parse(time.RFC3339Nano, status.CreatedAt)
		nextAt, _ := time.Parse(time.RFC3339Nano, next.CreatedAt)
		if !found || heldAt.After(nextAt) {
			current[status.Context] = status
			changed = true
		}
	}
	if changed {
		merged := make([]cistore.StatusRef, 0, len(current))
		for _, status := range current {
			merged = append(merged, status)
		}
		slices.SortFunc(merged, func(a, b cistore.StatusRef) int { return strings.Compare(a.Context, b.Context) })
		*incoming = merged
	}
	return changed
}
