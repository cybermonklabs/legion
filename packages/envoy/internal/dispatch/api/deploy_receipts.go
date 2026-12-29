package api

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// deployIdentifier is a GitHub identifier as a canonical decimal string: no sign, no leading zero
// and no more than nineteen digits, so every value fits a 64 bit integer and no JSON reader rounds
// it.
var deployIdentifier = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

type applyReceiptInput struct {
	OriginRepositoryID string `json:"origin_repository_id" required:"true"`
	RunID              string `json:"run_id" required:"true"`
	RunAttempt         string `json:"run_attempt" required:"true"`
	RecordKey          string `json:"record_key" required:"true"`
	ArchiveDigest      string `json:"archive_digest" required:"true"`
	Adopts             string `json:"adopts"`
}

type deployKeyQuery struct {
	Program            string `query:"program"`
	OriginRepositoryID string `query:"origin_repository_id"`
	RunID              string `query:"run_id"`
	RunAttempt         string `query:"run_attempt"`
	RecordKey          string `query:"record_key"`
}

func (q deployKeyQuery) empty() bool {
	return q.Program == "" && q.OriginRepositoryID == "" && q.RunID == "" && q.RunAttempt == "" && q.RecordKey == ""
}

func (q deployKeyQuery) whole() bool {
	return q.Program != "" && q.OriginRepositoryID != "" && q.RunID != "" && q.RunAttempt != "" && q.RecordKey != ""
}

func parseDeployIdentifier(value string) (int64, bool) {
	if !deployIdentifier.MatchString(value) {
		return 0, false
	}
	number, err := strconv.ParseInt(value, 10, 64)
	return number, err == nil
}

// receiptKeyOf reads the durable key of an Apply and destination, which both the post and the
// keyed read carry.
func receiptKeyOf(code apicode.Code, origin, run, attempt, recordKey string) (delivery.ApplyReceipt, error) {
	var key delivery.ApplyReceipt
	for _, field := range []struct {
		name, value string
		into        *int64
	}{
		{"origin_repository_id", origin, &key.OriginRepositoryID},
		{"run_id", run, &key.RunID},
		{"run_attempt", attempt, &key.RunAttempt},
	} {
		number, ok := parseDeployIdentifier(field.value)
		if !ok {
			return delivery.ApplyReceipt{}, errorf(code, "%s must be a positive decimal number of at most nineteen digits", field.name)
		}
		*field.into = number
	}
	if !deployProgram.MatchString(recordKey) {
		return delivery.ApplyReceipt{}, errorf(code, "record_key must be 1 to 64 lowercase letters, digits or hyphens")
	}
	key.RecordKey = recordKey
	return key, nil
}

func receiptOf(input applyReceiptInput) (delivery.ApplyReceipt, error) {
	receipt, err := receiptKeyOf(apicode.DeployReceiptInvalid, input.OriginRepositoryID, input.RunID, input.RunAttempt, input.RecordKey)
	if err != nil {
		return delivery.ApplyReceipt{}, err
	}
	if !deployImageDigest.MatchString(input.ArchiveDigest) {
		return delivery.ApplyReceipt{}, errorf(apicode.DeployReceiptInvalid, "archive_digest must be sha256: and 64 lowercase hexadecimal characters")
	}
	receipt.ArchiveDigest = input.ArchiveDigest
	if input.Adopts != "" {
		adopts, ok := parseDeployIdentifier(input.Adopts)
		if !ok {
			return delivery.ApplyReceipt{}, errorf(apicode.DeployReceiptInvalid, "adopts must be a positive decimal number of at most nineteen digits")
		}
		receipt.Adopts = &adopts
	}
	return receipt, nil
}

// recordReceiptDeploy records the deploy of one proved Apply at one destination. It runs the rules
// of the contract's order: the caller must be the configured recorder of the row, the receipt must
// come from the configured origin repository, a receipt carries no generation and a completion
// time, receipts must be admitted, and the durable key answers its own stored row before any
// GitHub read.
func (s *server) recordReceiptDeploy(ctx context.Context, actor model.Actor, input deployInput,
	record displaymodel.Deploy,
) (displaymodel.Deploy, bool, error) {
	receipt, err := receiptOf(*input.ApplyReceipt)
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	if !s.deps.DeployRecorderRows.allows(actor, record.Repo, record.Program) {
		return displaymodel.Deploy{}, false, errorf(apicode.DeployReceiptForbidden,
			"only this repository and program's configured deploy recorder records an Apply receipt")
	}
	if s.deps.DeployRecorderOrigin == 0 || receipt.OriginRepositoryID != s.deps.DeployRecorderOrigin {
		return displaymodel.Deploy{}, false, errorf(apicode.DeployReceiptInvalid,
			"origin_repository_id is not the configured origin repository of deploy receipts")
	}
	if input.Generation != nil {
		return displaymodel.Deploy{}, false, errorf(apicode.DeployReceiptInvalid,
			"a deploy with an Apply receipt carries no generation")
	}
	if input.DeployedAt == nil {
		return displaymodel.Deploy{}, false, errorf(apicode.DeployReceiptInvalid,
			"deployed_at is required with an Apply receipt: it is the Apply's completion time")
	}
	pool, err := s.readyPool()
	if err != nil {
		return displaymodel.Deploy{}, false, err
	}
	switch switched, err := delivery.DeployPointerSwitched(ctx, pool); {
	case err != nil:
		return displaymodel.Deploy{}, false, err
	case !switched:
		return displaymodel.Deploy{}, false, errorf(apicode.DeployReceiptsNotAdmitted,
			"this deployment does not admit Apply receipts yet")
	}
	stored, found, err := delivery.StoredDeployReceipt(ctx, pool, record, receipt)
	if answer, created, done := receiptAnswer(stored, found, err); done {
		return answer, created, nil
	} else if err != nil {
		return displaymodel.Deploy{}, false, applyReceiptError(err)
	}
	held, readErr := delivery.RepositoryHoldsCommit(ctx, s.deps.GitHub, record.Repo, record.Commit)
	if readErr == nil && !held {
		return displaymodel.Deploy{}, false, errorf(apicode.DeployCommitUnknown, "the repository holds no such commit")
	}
	if readErr != nil {
		slog.Info("dispatch: GitHub could not prove a deploy's commit", "repo", record.Repo, "commit", record.Commit, "error", readErr)
	}
	written, err := delivery.RecordReceiptDeploy(ctx, pool, s.deps.Events, record, receipt)
	if err != nil {
		return displaymodel.Deploy{}, false, applyReceiptError(err)
	}
	created := written.Status == delivery.ReceiptStored
	if created {
		partialWriteRecipients(ctx)
	}
	return written.Described(), created, nil
}

func receiptAnswer(stored delivery.StoredReceipt, found bool, err error) (displaymodel.Deploy, bool, bool) {
	if err != nil || !found {
		return displaymodel.Deploy{}, false, false
	}
	return stored.Described(), false, true
}

func applyReceiptError(err error) error {
	if conflict := (*delivery.DeployReceiptConflict)(nil); errors.As(err, &conflict) {
		return errorf(apicode.DeployReceiptConflict, "%s", conflict.Error())
	}
	if refused := (*delivery.DeployAdoptionRefused)(nil); errors.As(err, &refused) {
		return errorf(apicode.DeployReceiptInvalid, "%s", refused.Error())
	}
	if errors.Is(err, delivery.ErrDeployReceiptsNotAdmitted) {
		return errorf(apicode.DeployReceiptsNotAdmitted, "this deployment does not admit Apply receipts yet")
	}
	return err
}

// keyedDeploy reads the one deploy row a durable receipt key names, with the key as the server
// stored it. It is the readback that proves which row an Apply holds; a key that names no row
// answers an empty list.
func (s *server) keyedDeploy(ctx context.Context, repo string, key deployKeyQuery) ([]displaymodel.Deploy, error) {
	if !key.whole() {
		return nil, errorf(apicode.DeployInput,
			"a keyed deploy read names program, origin_repository_id, run_id, run_attempt and record_key together")
	}
	if !deployProgram.MatchString(key.Program) {
		return nil, errorf(apicode.DeployInput, "program must be 1 to 64 lowercase letters, digits or hyphens")
	}
	receipt, err := receiptKeyOf(apicode.DeployInput, key.OriginRepositoryID, key.RunID, key.RunAttempt, key.RecordKey)
	if err != nil {
		return nil, err
	}
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return nil, errorf(apicode.DatabaseUnavailable, "database unavailable")
	}
	deploy, found, err := delivery.KeyedDeploy(ctx, s.deps.Store.Pool, repo, key.Program, receipt)
	if err != nil || !found {
		return []displaymodel.Deploy{}, err
	}
	return []displaymodel.Deploy{deploy}, nil
}

func deployKeyOf(r *http.Request) deployKeyQuery {
	values := r.URL.Query()
	return deployKeyQuery{
		Program: values.Get("program"), OriginRepositoryID: values.Get("origin_repository_id"),
		RunID: values.Get("run_id"), RunAttempt: values.Get("run_attempt"), RecordKey: values.Get("record_key"),
	}
}
