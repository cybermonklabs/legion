package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/contracts"
)

const rawWriteRequestHeader = "X-Dispatch-Write-Request"
const rawWriteReceiptHeader = "X-Dispatch-Write-Receipt"

type rawWriteReceipt struct {
	nonce, method, path, query, requestDigest string
	resource                                  string
}

type rawIssueReceiptKey struct{}

func prepareRawWriteReceipt(r *http.Request, body []byte) *rawWriteReceipt {
	switch RouteName(r.Context()) {
	case "POST /api/v1/issues", "POST /api/v1/artifacts/{id}/edits",
		"POST /api/v1/issues/{key}/artifacts/{slug}/edits", "POST /api/v1/projects/{key}/artifacts/{slug}/edits":
	default:
		return nil
	}
	values := r.Header.Values(rawWriteRequestHeader)
	if len(values) != 1 || len(r.Header.Values(contracts.IdempotencyKeyHeader)) != 0 {
		return nil
	}
	nonce, err := uuid.Parse(values[0])
	if err != nil || nonce == uuid.Nil || nonce.String() != values[0] {
		return nil
	}
	return &rawWriteReceipt{
		nonce: nonce.String(), method: r.Method, path: r.URL.EscapedPath(), query: r.URL.RawQuery,
		requestDigest: rawWriteSHA256(body),
	}
}

func markRawWriteReceipt(r *http.Request, raw *rawWriteReceipt, resource string) {
	if raw == nil {
		return
	}
	if capture, ok := r.Context().Value(writeCaptureKey{}).(*writeEventCapture); ok {
		raw.resource = resource
		capture.rawReceipt = raw
	}
}

func markRawIssueReceipt(r *http.Request, key string) {
	receipt, _ := r.Context().Value(rawIssueReceiptKey{}).(*rawWriteReceipt)
	markRawWriteReceipt(r, receipt, key)
}

func rawWriteSHA256(body []byte) string {
	digest := sha256.Sum256(body)
	return hex.EncodeToString(digest[:])
}

func (w *WriteRecipientWriter) writeRawReceiptJSON(status int, body any, receipt *rawWriteReceipt) {
	var rendered bytes.Buffer
	if err := json.NewEncoder(&rendered).Encode(body); err != nil {
		w.server.WriteHandlerError(w.ResponseWriter, w.request, err)
		return
	}
	fields := []string{
		"dispatch-raw-write-v1", receipt.nonce, receipt.method, receipt.path, receipt.query,
		receipt.resource, strconv.Itoa(status), receipt.requestDigest, rawWriteSHA256(rendered.Bytes()),
	}
	w.Header().Set(rawWriteReceiptHeader, "v1."+receipt.resource+"."+rawWriteSHA256([]byte(strings.Join(fields, "\x00"))))
	w.Header().Set("Content-Type", "application/json")
	w.ResponseWriter.WriteHeader(status)
	if _, err := w.ResponseWriter.Write(rendered.Bytes()); err != nil {
		slog.Warn("dispatch: write json failed", "error", err)
	}
}
