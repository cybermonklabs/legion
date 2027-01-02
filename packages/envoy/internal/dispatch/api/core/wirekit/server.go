package wirekit

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"io"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// Queryer is the pgx surface shared by *store.Pool and pgx.Tx, so one loader
// serves both the plain-read and in-transaction paths. A loader that reads
// several statements at once queues them in one batch on it (LoadArtifactDetails)
// rather than spending a round trip on each.
type Queryer interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults
}

func Errorf(code apicode.Code, format string, args ...any) *apicode.Refused {
	return apicode.Refuse(code, format, args...)
}

func InputErrorf(input string, code apicode.Code, format string, args ...any) *apicode.Refused {
	return apicode.RefuseInput(input, code, format, args...)
}

// maxJSONRequestBytes is the most bytes of a JSON body a route reads when its body has no limit of
// its own (routeRow.BodyLimit): the contract's bound, contracts.JSONRequestMaxBytes, which the dashboard
// holds a write of a priority's text within, as the int64 http.MaxBytesReader takes.
const MaxJSONRequestBytes int64 = contracts.JSONRequestMaxBytes

// RefusedBodyError is the end of a body whose request the server refused while it read that body.
type RefusedBodyError struct{ Refusal error }

func (e RefusedBodyError) Error() string { return e.Refusal.Error() }

func (e RefusedBodyError) Unwrap() error { return e.Refusal }

func BodyRefused(err error) bool {
	_, refused := errors.AsType[RefusedBodyError](err)
	return refused
}

func EncodeJSONLine(out io.Writer, body any) error {
	if err := jsonv2.MarshalWrite(out, body, json.DefaultOptionsV1()); err != nil {
		return fmt.Errorf("encode JSON: %w", err)
	}
	if _, err := io.WriteString(out, "\n"); err != nil {
		return fmt.Errorf("end the JSON line: %w", err)
	}
	return nil
}
