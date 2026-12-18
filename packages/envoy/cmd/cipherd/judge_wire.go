//go:build !cipherd_no_judge

package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/redact"
)

// judgeDispatchTimeout bounds each of the in-process judge's Dispatch GETs (the issue, its spec
// document and the ask the reason cites). A run's own budget already ends a read whose server never
// answers, but that budget is shared with the model call, so a client with no timeout of its own
// would let one stalled read eat the whole run. Ten seconds is wake.Envoy's own bound for the same
// kind of call, an authorized GET against a service inside the cluster.
const judgeDispatchTimeout = 10 * time.Second

// localJudgeBroker is judge.Broker answered in this process: the in-process judge reads the
// requests it holds and posts its verdicts through the same two calls of the request machine that
// GET /v1/judge/held and POST /v1/judge/verdicts make for cipher-judge (requests.Machine.JudgeHeld,
// requests.Machine.CommitVerdict). So both owners decide through one transaction and one grant
// writer, and neither keeps a policy engine of its own.
type localJudgeBroker struct{ m *requests.Machine }

// Held is one page of the requests the judge holds now.
func (b localJudgeBroker) Held(ctx context.Context, after string) (wire.JudgeHeldResponse, error) {
	return b.m.JudgeHeld(ctx, after, "")
}

// Record is one held request with its facts read now, and judge.ErrNotHolding once the judge holds
// it no longer.
func (b localJudgeBroker) Record(ctx context.Context, recordID string) (wire.JudgeHeldRecord, error) {
	held, err := b.m.JudgeHeld(ctx, "", recordID)
	switch {
	case errors.Is(err, requests.ErrJudgeHoldEnded):
		return wire.JudgeHeldRecord{}, fmt.Errorf("%w: %w", judge.ErrNotHolding, err)
	case err != nil:
		return wire.JudgeHeldRecord{}, err
	case len(held.Records) != 1 || held.Records[0].RecordID != recordID:
		return wire.JudgeHeldRecord{}, fmt.Errorf("the broker answered the record %s with %d records", recordID, len(held.Records))
	}
	return held.Records[0], nil
}

// Verdict commits one run's verdict in the decision's own transaction and answers what became of
// the request, or the refusal judge acts on, with the line postJudgeVerdict writes for the same
// outcome, naming the caller in-process.
func (b localJudgeBroker) Verdict(ctx context.Context, v wire.JudgeVerdict) (wire.JudgeVerdictResponse, error) {
	verdict, err := b.m.CommitVerdict(ctx, v)
	line := answer.ClipFields([]any{"caller", "in-process", "record", v.RecordID, "model", v.Model, "outcome", v.Outcome})
	switch {
	case errors.Is(err, requests.ErrScopeChanged):
		slog.Info("broker judge: the verdict's scope changed, so the request went to its person", append(line, "code", "SCOPE_CHANGED")...)
		return wire.JudgeVerdictResponse{}, fmt.Errorf("%w: %w", judge.ErrScopeChanged, err)
	case errors.Is(err, requests.ErrVerdictIssueMismatch):
		slog.Info("broker judge: the verdict's reason names another issue, so the request went to its person", append(line, "code", "VERDICT_ISSUE_MISMATCH")...)
		return wire.JudgeVerdictResponse{}, fmt.Errorf("%w: %w", judge.ErrVerdictIssueMismatch, err)
	case errors.Is(err, requests.ErrJudgeHoldEnded):
		slog.Info("broker judge: the verdict names a record the judge does not hold, so nothing was written", append(line, "code", "JUDGE_NOT_HOLDING")...)
		return wire.JudgeVerdictResponse{}, fmt.Errorf("%w: %w", judge.ErrNotHolding, err)
	case err != nil:
		return wire.JudgeVerdictResponse{}, err
	}
	slog.Info("broker judge: committed a verdict", append(line, "verdict", verdict)...)
	return wire.JudgeVerdictResponse{Verdict: verdict}, nil
}

// wireJudge gives m the broker's in-process model judge where its legacy settings turn it on
// (config.Config.JudgeInProcess), and logs in one line which judge this broker runs: on for the
// in-process judge, remote for cipher-judge as the caller judge (config.Config.JudgeRemote), off
// for neither. config.Load refuses both at once, so a broker runs one owner or none. remote says
// only that the broker holds requests for cipher-judge, not that cipher-judge is running.
//
// The in-process judge is the real judge, cipher-judge's own core (judge.New), answered by the
// request machine in this process (localJudgeBroker): its model and its Dispatch reads are the
// legacy settings', presenting the identity token of the machine or of BROKER_JUDGE_MODEL_ACCOUNT.
// Until the switch to cipher-judge serve it asks its model only about judge.InitialSources served
// as themselves (judge.InitialOnly); any other key goes to its person with no model call, and no
// legacy setting stands for an admitted-keys entry. The hook the machine calls for each request it
// commits held for the judge reads the request and offers it to the runner, and returns at once,
// so nothing of a run is on the requester's path.
//
// ctx is main's own signal.NotifyContext, which the first SIGTERM cancels, and not boot's
// `serving`, which outlives the drain: every run hangs off it, so a run in flight when the broker
// is asked to stop ends there, before the drain, and leaves its request held until its hold ends,
// when it reaches its person.
func wireJudge(ctx context.Context, cfg config.Config, m *requests.Machine) {
	switch {
	case cfg.JudgeInProcess():
		account := ciphertoken.NewGoogleAccount(cfg.JudgeModelAudience)
		account.ServiceAccount = cfg.JudgeModelAccount
		broker := localJudgeBroker{m: m}
		dispatch := judge.Dispatch{
			BaseURL: cfg.JudgeDispatchURL, Account: ciphertoken.NewAccountToken("BROKER_JUDGE_DISPATCH_TOKEN_FILE", cfg.JudgeDispatchTokenFile),
			HTTP: &http.Client{Timeout: judgeDispatchTimeout}, Commit: buildRelease(),
		}
		runner := judge.New(ctx, judge.Options{
			Broker:     broker,
			Dispatch:   dispatch,
			Model:      judge.NewModel(cfg.JudgeModelURL, cfg.JudgeModel, cfg.JudgeModelProtocol, account),
			Admitted:   judge.InitialOnly(),
			SkipChecks: cfg.JudgeTestSkipChecks,
		})
		m.Judge = func(recordID string) {
			go func() {
				rec, err := broker.Record(ctx, recordID)
				if err != nil {
					slog.Warn("broker judge: the in-process judge could not read a request it holds; the request reaches its person when its hold ends",
						"record", recordID, "err", err)
					return
				}
				runner.Consider(rec)
			}()
		}
		slog.Info("model judge", "state", "on", "model", cfg.JudgeModel, "protocol", cfg.JudgeModelProtocol,
			"dispatch", redact.URL(cfg.JudgeDispatchURL), "identity", cmp.Or(account.ServiceAccount, "metadata"),
			"skip_checks", cfg.JudgeTestSkipChecks, "initial_sources", strings.Join(judge.InitialSources, ","))
	case cfg.JudgeRemote():
		slog.Info("model judge", "state", "remote", "detail", "BROKER_API_ACCOUNTS names the caller judge, so cipher-judge, a program of its own, decides each request whose every key needing a decision is a judge key, and the broker holds such a request for it")
	case cfg.PolicyConfiguration.SignInOff:
		slog.Info("model judge", "state", "off", "detail", "BROKER_SIGNIN=off: no request waits for a person, since every one a person would decide is denied at once, so there is nothing for a judge to decide")
	default:
		slog.Info("model judge", "state", "off", "detail", "none of "+strings.Join(config.JudgeSettings[:3], ", ")+" is set and BROKER_API_ACCOUNTS names no caller judge, so every human-tier request waits for the person who decides it today")
	}
}
