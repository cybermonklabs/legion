//go:build censusautomation

package integration_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	iamcredentials "google.golang.org/api/iamcredentials/v1"

	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsholdwire"
)

func TestCensusRequiresProductionSnapshotAcknowledgmentBeforeAndAfterTheJob(t *testing.T) {
	t.Parallel()
	binary := integrationCLI(t, "-tags", "hubruletest")
	r := newRig(t)
	for _, noRow := range []bool{false, true} {
		for _, safetyRead := range []int{1, 2} {
			for _, version := range []struct {
				name     string
				values   []string
				accepted bool
			}{
				{"supported", []string{"1"}, true},
				{"missing", nil, false},
				{"empty", []string{""}, false},
				{"unsupported", []string{"2"}, false},
				{"repeated", []string{"1", "1"}, false},
				{"mixed repeated", []string{"1", "2"}, false},
				{"comma combined", []string{"1, 1"}, false},
			} {
				t.Run(fmt.Sprintf("no-row=%v/read=%d/%s", noRow, safetyRead, version.name), func(t *testing.T) {
					status := http.StatusOK
					if noRow {
						r.clearRows(t)
						status = http.StatusNotFound
					} else {
						r.storeRow(t, "released", 2*time.Hour, r.holdKey)
					}
					fixture := r.fixture(t, nil)
					handler, brokerURL := r.broker(t, false, nil)
					handler.rewrite = func(read int, response *httptest.ResponseRecorder) {
						if read != safetyRead {
							return
						}
						response.Header().Del(natsholdwire.SnapshotHeader)
						if version.values != nil {
							response.Header()[natsholdwire.SnapshotHeader] = version.values
						}
					}
					stdout := readCensus(t, binary, fixture, brokerURL, reader, readerAudience)
					reads := safetyRead
					if version.accepted {
						reads = 2
						requireCensusReason(t, stdout, "", "")
					} else {
						requireCensusReason(t, stdout, "hold_unreadable", "acknowledgment")
					}
					answers := handler.responses()
					requireRouteAnswer(t, answers, reads, status, "")
					require.Len(t, answers, reads, "no downgrade or extra hold poll")
					if safetyRead == 1 && !version.accepted {
						require.Zero(t, fixture.Effects().Jobs)
					}
				})
			}
		}
	}
}

func TestProductionNoRowMetadataStaysStrict(t *testing.T) {
	t.Parallel()
	binary := integrationCLI(t, "-tags", "hubruletest")
	r := newRig(t)
	for _, metadata := range []struct {
		name     string
		value    string
		accepted bool
	}{
		{"production", "", true},
		{"absent", "absent", true},
		{"valid", `"0123456789abcdef0123456789abcdef"`, true},
		{"null", `null`, false},
		{"empty", `""`, false},
		{"wrong type", `123`, false},
		{"uppercase", `"0123456789ABCDEF0123456789ABCDEF"`, false},
		{"short", `"0123456789abcdef"`, false},
		{"nonhex", `"0123456789abcdef0123456789abcdeg"`, false},
		{"duplicate", `"0123456789abcdef0123456789abcdef","answer_id":"0123456789abcdef0123456789abcdef"`, false},
		{"unrelated", `"0123456789abcdef0123456789abcdef","served_by":"broker"`, false},
	} {
		t.Run(metadata.name, func(t *testing.T) {
			fixture := r.fixture(t, nil)
			handler, brokerURL := r.broker(t, false, nil)
			handler.rewrite = func(_ int, response *httptest.ResponseRecorder) {
				var fields map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(response.Body.Bytes(), &fields))
				require.NotEmpty(t, fields["answer_id"], "the production wrapper supplied metadata")
				if metadata.value == "" {
					return
				}
				delete(fields, "answer_id")
				body, err := json.Marshal(fields)
				require.NoError(t, err)
				if metadata.value != "absent" {
					body = append(body[:len(body)-1], []byte(`,"answer_id":`+metadata.value+`}`)...)
				}
				response.Body = bytes.NewBuffer(body)
			}
			stdout := readCensus(t, binary, fixture, brokerURL, reader, readerAudience)
			if metadata.accepted {
				requireCensusReason(t, stdout, "", "")
				require.Len(t, handler.responses(), 2)
			} else {
				requireCensusReason(t, stdout, "hold_unreadable", "no_row")
				require.Len(t, handler.responses(), 1)
				require.Zero(t, fixture.Effects().Jobs)
			}
		})
	}
}

func TestProductionSnapshotErrorsNeverAcknowledge(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"signature", "floor", "database", "authentication"} {
		t.Run(fault, func(t *testing.T) {
			r := newRig(t)
			row := r.storeRow(t, "released", 2*time.Hour, r.holdKey)
			fixture := r.fixture(t, nil)
			token := mintReaderToken(t, fixture, iamcredentials.GenerateIdTokenRequest{Audience: readerAudience, IncludeEmail: true})
			handler, brokerURL := r.broker(t, true, nil)
			status, body := readHoldRoute(t, brokerURL, token)
			require.Equal(t, http.StatusOK, status, "%s", body)
			requireRouteAnswer(t, handler.responses(), 1, http.StatusOK, "")
			wantStatus, wantCode := http.StatusConflict, "bad_signature"
			switch fault {
			case "signature":
				_, err := r.pool.Exec(testwait.Context(t), "update "+r.table+" set sig = ''")
				require.NoError(t, err)
			case "floor":
				signature, err := signedrecord.Sign(r.holdKey, signedrecord.HoldRow(8, "released", "previous-hold", row.signedAt))
				require.NoError(t, err)
				_, err = r.pool.Exec(testwait.Context(t), "update "+r.table+" set gen = 8, sig = $1", signature)
				require.NoError(t, err)
				status, body = readHoldRoute(t, brokerURL, token)
				require.Equal(t, http.StatusOK, status, "%s", body)
				_, err = r.pool.Exec(testwait.Context(t), "update "+r.table+" set gen = 7, sig = $1", row.signature)
				require.NoError(t, err)
				wantCode = "below_floor"
			case "database":
				_, err := r.pool.Exec(testwait.Context(t), "alter table "+r.table+" rename to nats_hold_unavailable")
				require.NoError(t, err)
				wantStatus, wantCode = http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE"
			case "authentication":
				token = "unlisted"
				wantStatus, wantCode = http.StatusForbidden, "not_operator"
			}
			status, body = readHoldRoute(t, brokerURL, token)
			require.Equal(t, wantStatus, status, "%s", body)
			answers := handler.responses()
			got := answers[len(answers)-1]
			require.Empty(t, got.ack, "refusal through production middleware has no acknowledgment")
			var fields map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(body, &fields))
			require.NotContains(t, fields, "gen")
			var code string
			field := fields["error"]
			if fault == "database" {
				field = fields["code"]
			}
			require.NoError(t, json.Unmarshal(field, &code))
			require.Equal(t, wantCode, code)
		})
	}
}

func legionPlanted542() {
	x := 542
	x = x // planted 542
	_ = x
}
