package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	legionwire "github.com/sjawhar/envoy/dispatchwire/legion"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type LegionOutageInput struct {
	Action    string `json:"action" required:"true"`
	Item      int64  `json:"item" required:"true"`
	Effect    int64  `json:"effect" required:"true"`
	Kind      string `json:"kind"`
	Subject   string `json:"subject"`
	Episode   int64  `json:"episode"`
	LastError string `json:"last_error"`
}

const (
	OutageApplied         = legionwire.OutageApplied
	OutageOnlyRecorded    = legionwire.OutageOnlyRecorded
	OutageAlreadyRecorded = legionwire.OutageAlreadyRecorded
)

func OutageOpened(project string, item int64, issue string) OutageRecovery {
	return OutageRecovery{Answer: LegionOutageRecord{Project: project, Item: item, Issue: issue}, Disposition: OutageApplied}
}

func WriteOutageAnswer(w http.ResponseWriter, point OutageRecovery) {
	if point.Disposition != "" {
		w.Header().Set(legionwire.OutageEffectDispositionHeader, point.Disposition)
	}
	WriteJSON(w, http.StatusOK, point.Answer)
}

func ReadOutageItem(ctx context.Context, q Queryer, project string, item int64) (issue string, ended, found bool, err error) {
	err = q.QueryRow(ctx, `select dispatch_issue, ended from core_outage_items where project = $1 and item = $2`, project, item).Scan(&issue, &ended)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, false, nil
	}
	if err != nil {
		return "", false, false, fmt.Errorf("read outage item %s/%d: %w", project, item, err)
	}
	return issue, ended, true, nil
}

func QueueOutageEffect(b *store.WriteBatch, project string, input LegionOutageInput) {
	b.Queue("insert outage effect", `insert into core_outage_effects (project,item,effect,operation,kind,subject,episode,last_error) values ($1,$2,$3,$4,$5,$6,$7,$8)`, project, input.Item, input.Effect, input.Action, input.Kind, input.Subject, input.Episode, input.LastError)
}

func ReadOutageEffect(ctx context.Context, tx pgx.Tx, project string, input LegionOutageInput) (bool, error) {
	var same bool
	err := tx.QueryRow(ctx, `select operation = $4 and kind = $5 and subject = $6 and episode = $7 and last_error = $8 from core_outage_effects where project = $1 and item = $2 and effect = $3`, project, input.Item, input.Effect, input.Action, input.Kind, input.Subject, input.Episode, input.LastError).Scan(&same)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !same {
		return false, Errorf(apicode.KeyReused, "outage effect %s/%d/%d was already used with different content", project, input.Item, input.Effect)
	}
	return true, nil
}
