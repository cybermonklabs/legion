package streams

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/streamset"
	"github.com/sjawhar/envoy/natsgrant"
)

type missingPages struct {
	read    func(subject string, offset int) any
	latency time.Duration
}

type noMissingRetry struct{ clock.Clock }

func (noMissingRetry) Sleep(context.Context, time.Duration) error {
	return errors.New("no-retry control")
}

func (p missingPages) RequestWithContext(ctx context.Context, subject string, raw []byte) (*nats.Msg, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var request pageRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &request); err != nil {
			return nil, err
		}
	}
	body, err := json.Marshal(p.read(subject, request.Offset))
	if p.latency > 0 {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(p.latency):
		}
	}
	return &nats.Msg{Data: body}, err
}

func missingPage(names ...string) map[string]any {
	return map[string]any{"total": len(names), "offset": 0, "missing": names, "streams": []any{}}
}

func missingCensusInput() CensusInput {
	return CensusInput{
		Phase: func(context.Context) (natsgrant.OperatorPhase, error) {
			return natsgrant.OperatorPhaseHeld, nil
		},
		Families: []string{"session"},
		Cutovers: func(context.Context) (map[string]string, error) {
			return map[string]string{"session": CutoverDone}, nil
		},
		Barrier: func(context.Context, string) error { return nil },
		MetaBarrier: func(ctx context.Context, listing func(context.Context) error) error {
			return listing(ctx)
		},
		RecordedSessionConsumers: func(context.Context) ([]ConsumerShape, error) { return nil, nil },
		RecordedFreshNames: func(context.Context) (map[string][]string, map[string]string, error) {
			return nil, nil, nil
		},
	}
}

func TestTheCensusListsAgainFromZeroUntilAMissingStreamReturns(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		inside := false
		var offsets []int
		var deletes []string
		api := missingPages{read: func(subject string, offset int) any {
			switch subject {
			case streamNamesSubject:
				require.True(t, inside)
				return map[string]any{"total": 2, "offset": 0, "streams": []string{"CURRENT", "RETURNED"}}
			case streamListSubject:
				require.True(t, inside)
				offsets = append(offsets, offset)
				if offset == 0 {
					name := "OBSOLETE"
					if time.Since(started) >= 2*time.Second {
						name = "CURRENT"
					}
					return map[string]any{"total": 2, "offset": 0, "streams": []any{map[string]any{"config": map[string]string{"name": name}}}}
				}
				if time.Since(started) < 2*time.Second {
					return map[string]any{"total": 2, "offset": 1, "streams": []any{}, "missing": []string{"RETURNED"}}
				}
				return map[string]any{"total": 2, "offset": 1, "streams": []any{map[string]any{"config": map[string]string{"name": "RETURNED"}}}}
			case streamInfoSubject(bus.Stream):
				return map[string]any{"error": map[string]any{"code": 404, "err_code": 10059, "description": "stream not found"}}
			default:
				require.False(t, inside, "a write ran before the meta barrier completed")
				deletes = append(deletes, subject)
				return map[string]any{"success": true}
			}
		}}
		in := missingCensusInput()
		in.MetaBarrier = func(ctx context.Context, listing func(context.Context) error) error {
			inside = true
			err := listing(ctx)
			inside = false
			return err
		}
		in.Clock = noMissingRetry{clock.Real()}
		control, err := Census(context.Background(), api, in)
		require.NoError(t, err)
		require.Equal(t, 2, control.ExitCode(), "%v", control.Lines())
		require.Contains(t, control.Unknown[0], "RETURNED")
		require.Contains(t, control.Unknown[0], "no-retry control")
		require.Empty(t, control.Changes)
		require.Empty(t, deletes)
		require.Zero(t, time.Since(started))
		offsets = nil
		in.Clock = nil
		report, err := Census(context.Background(), api, in)
		require.NoError(t, err)
		require.Equal(t, 1, report.ExitCode(), "%v", report.Lines())
		require.Empty(t, report.Unknown)
		require.Equal(t, []string{"$JS.API.STREAM.DELETE.CURRENT", "$JS.API.STREAM.DELETE.RETURNED"}, deletes)
		require.Equal(t, []int{0, 1, 0, 1, 0, 1}, offsets)
		require.Equal(t, 2*time.Second, time.Since(started))
	})
}

func TestTheCensusMissingStreamWaitEndsAtThirtySeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, reads := time.Now(), 0
		api := missingPages{read: func(subject string, offset int) any {
			reads++
			require.Equal(t, streamListSubject, subject)
			require.Zero(t, offset)
			if time.Since(started) < 2*time.Second {
				return missingPage("RETURNED", "STILL_MISSING")
			}
			return missingPage("STILL_MISSING")
		}}
		report, err := Census(context.Background(), api, missingCensusInput())
		require.NoError(t, err)
		require.Equal(t, 2, report.ExitCode())
		require.Empty(t, report.Changes)
		require.Contains(t, report.Unknown[0], "missing [STILL_MISSING]")
		require.NotContains(t, report.Unknown[0], "RETURNED")
		require.Equal(t, 30*time.Second, time.Since(started))
		require.Equal(t, 30, reads)
	})
}

func TestTheCensusMissingStreamWaitBoundsAnInFlightListing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, reads := time.Now(), 0
		api := missingPages{latency: 7 * time.Second, read: func(subject string, offset int) any {
			require.Equal(t, streamListSubject, subject)
			require.Zero(t, offset)
			reads++
			return missingPage("SLOW")
		}}
		report, err := Census(context.Background(), api, missingCensusInput())
		require.NoError(t, err)
		require.Equal(t, 2, report.ExitCode())
		require.Empty(t, report.Changes)
		require.Contains(t, report.Unknown[0], "SLOW")
		require.Equal(t, 30*time.Second, time.Since(started))
		require.Equal(t, 4, reads)
	})
}

func TestTheCensusMissingStreamWaitKeepsAShorterDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
		defer cancel()
		reads := 0
		api := missingPages{read: func(string, int) any {
			reads++
			return missingPage("MISSING")
		}}
		report, err := Census(ctx, api, missingCensusInput())
		require.NoError(t, err)
		require.Equal(t, 2, report.ExitCode())
		require.Empty(t, report.Changes)
		require.Contains(t, report.Unknown[0], "MISSING")
		require.Contains(t, report.Unknown[0], "context deadline exceeded")
		require.Equal(t, 1500*time.Millisecond, time.Since(started))
		require.Equal(t, 2, reads)
	})
}

func TestTheCensusDoesNotRetryAnOfflineStreamOrAnotherFailure(t *testing.T) {
	for name, page := range map[string]any{
		"offline":          map[string]any{"total": 1, "offset": 0, "missing": []string{"OFFLINE"}, "offline": map[string]string{"OFFLINE": "unsupported"}},
		"wrong offset":     map[string]any{"total": 1, "offset": 1, "missing": []string{"MISSING"}},
		"duplicate":        map[string]any{"total": 2, "offset": 0, "missing": []string{"DUPLICATE", "DUPLICATE"}},
		"too many entries": map[string]any{"total": 0, "offset": 0, "missing": []string{"MISSING"}},
		"API error":        map[string]any{"error": map[string]any{"code": 503, "err_code": 10008, "description": "unavailable"}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				started, reads := time.Now(), 0
				api := missingPages{read: func(string, int) any { reads++; return page }}
				report, err := Census(context.Background(), api, missingCensusInput())
				require.NoError(t, err)
				require.Equal(t, 2, report.ExitCode())
				require.Empty(t, report.Changes)
				if name == "offline" {
					require.Contains(t, report.Unknown[0], "offline")
				}
				require.Equal(t, 1, reads)
				require.Zero(t, time.Since(started))
			})
		})
	}
}

func TestTheStreamListingKeepsAcceptedAbsencesAndStopsOnTheirFailedProof(t *testing.T) {
	for _, proof := range []error{nil, errors.New("a member still holds this stream")} {
		t.Run(fmt.Sprint(proof), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				started, reads := time.Now(), 0
				api := missingPages{read: func(subject string, _ int) any {
					if subject == streamNamesSubject {
						return map[string]any{"total": 1, "offset": 0, "streams": []string{"ABSENT"}}
					}
					reads++
					return missingPage("ABSENT")
				}}
				listed, missing, err := ListStreams(context.Background(), api, func(context.Context, []string) error { return proof })
				if proof != nil {
					require.ErrorIs(t, err, proof)
				} else {
					require.NoError(t, err)
					require.Empty(t, listed)
					require.Equal(t, []string{"ABSENT"}, missing)
				}
				require.Equal(t, 1, reads)
				require.Zero(t, time.Since(started))
			})
		})
	}
}

func TestTheCensusMissingStreamWaitEndsOnAnInterrupt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		started, reads := time.Now(), 0
		api := missingPages{read: func(string, int) any {
			reads++
			if reads == 2 {
				cancel()
			}
			return missingPage("MISSING")
		}}
		report, err := Census(ctx, api, missingCensusInput())
		require.NoError(t, err)
		require.Equal(t, 2, report.ExitCode())
		require.Contains(t, report.Unknown[0], "context canceled")
		require.Contains(t, report.Unknown[0], "MISSING")
		require.Equal(t, time.Second, time.Since(started))
		require.Equal(t, 2, reads)
	})
}

func TestTheCensusDoesNotRetryOtherListingsMissingEntries(t *testing.T) {
	for _, failed := range []string{streamNamesSubject, consumerListSubject + recordsStream} {
		t.Run(failed, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				started, lists := time.Now(), 0
				api := missingPages{read: func(subject string, _ int) any {
					if subject == failed {
						return missingPage("ABSENT")
					}
					if subject == streamListSubject {
						lists++
						return map[string]any{"total": 1, "streams": []streamset.Info{{StreamInfo: nats.StreamInfo{Config: nats.StreamConfig{Name: recordsStream}}}}}
					}
					return map[string]any{"total": 1, "streams": []string{recordsStream}}
				}}
				report, err := Census(context.Background(), api, missingCensusInput())
				require.NoError(t, err)
				require.Equal(t, 2, report.ExitCode())
				require.Empty(t, report.Changes)
				require.Contains(t, report.Unknown[0], failed)
				require.Equal(t, 1, lists)
				require.Zero(t, time.Since(started))
			})
		})
	}
}

func TestTheStreamListingStillReturnsMissingImmediately(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started, reads := time.Now(), 0
		api := missingPages{read: func(string, int) any { reads++; return missingPage("MISSING") }}
		_, _, err := ListStreams(context.Background(), api, nil)
		require.ErrorContains(t, err, "missing [MISSING]")
		require.Equal(t, 1, reads)
		require.Zero(t, time.Since(started))
	})
}

func TestTheCensusMissingStreamWaitChangesNoRetention(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		started := time.Now()
		config := nats.StreamConfig{Name: bus.Stream, Retention: nats.InterestPolicy}
		var writes []string
		api := missingPages{read: func(subject string, offset int) any {
			switch subject {
			case streamListSubject:
				require.Zero(t, offset)
				return map[string]any{"total": 2, "streams": []nats.StreamInfo{{Config: config}}, "missing": []string{"MISSING"}}
			case streamInfoSubject(bus.Stream):
				return nats.StreamInfo{Config: config}
			case "$JS.API.STREAM.UPDATE." + bus.Stream:
				writes = append(writes, subject)
				config.Retention = nats.LimitsPolicy
				return map[string]any{"success": true}
			default:
				t.Fatalf("unexpected request %s", subject)
				return nil
			}
		}}
		report, err := Census(context.Background(), api, missingCensusInput())
		require.NoError(t, err)
		require.Equal(t, 2, report.ExitCode())
		require.Contains(t, report.Unknown[0], "missing [MISSING]")
		require.Empty(t, report.Changes)
		require.Empty(t, report.Pages)
		require.Empty(t, writes)
		require.Equal(t, nats.InterestPolicy, config.Retention)
		require.Equal(t, 30*time.Second, time.Since(started))
	})
}

func TestTheCensusRelistsAfterChangingRetention(t *testing.T) {
	for _, incomplete := range []bool{false, true} {
		t.Run(fmt.Sprintf("incomplete=%t", incomplete), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				started := time.Now()
				config := nats.StreamConfig{Name: bus.Stream, Retention: nats.InterestPolicy}
				barriers, consumerLists := 0, 0
				inside := false
				var writes []string
				api := missingPages{read: func(subject string, offset int) any {
					switch subject {
					case streamListSubject:
						require.True(t, inside)
						require.Zero(t, offset)
						if barriers == 2 && incomplete {
							return missingPage(bus.Stream)
						}
						return map[string]any{"total": 1, "streams": []nats.StreamInfo{{Config: config}}}
					case streamNamesSubject:
						require.True(t, inside)
						return map[string]any{"total": 1, "streams": []string{bus.Stream}}
					case consumerListSubject + bus.Stream:
						require.True(t, inside)
						consumerLists++
						name := "stale"
						if barriers == 2 {
							name = "fresh"
						}
						return map[string]any{"total": 1, "consumers": []nats.ConsumerInfo{{Name: name}}}
					case streamInfoSubject(bus.Stream):
						return nats.StreamInfo{Config: config}
					case "$JS.API.STREAM.UPDATE." + bus.Stream:
						require.False(t, inside)
						writes = append(writes, subject)
						config.Retention = nats.LimitsPolicy
						return map[string]any{"success": true}
					default:
						require.False(t, inside)
						writes = append(writes, subject)
						return map[string]any{"success": true}
					}
				}}
				in := missingCensusInput()
				in.MetaBarrier = func(ctx context.Context, listing func(context.Context) error) error {
					barriers++
					inside = true
					err := listing(ctx)
					inside = false
					return err
				}
				report, err := Census(context.Background(), api, in)
				require.NoError(t, err)
				require.Equal(t, 2, barriers)
				require.Equal(t, "set retention from Interest to Limits", report.Changes[0].What)
				require.Len(t, report.Pages, 1)
				if incomplete {
					require.Equal(t, 2, report.ExitCode())
					require.Contains(t, report.Unknown[0], "after the retention change")
					require.Len(t, report.Changes, 1)
					require.Equal(t, []string{"$JS.API.STREAM.UPDATE." + bus.Stream}, writes)
					require.Equal(t, 1, consumerLists)
					require.Equal(t, 30*time.Second, time.Since(started))
				} else {
					require.Zero(t, report.ExitCode(), "%v", report.Lines())
					require.Equal(t, []string{"$JS.API.STREAM.UPDATE." + bus.Stream, "$JS.API.CONSUMER.DELETE." + bus.Stream + ".fresh"}, writes)
					require.Equal(t, 2, consumerLists)
					require.Zero(t, time.Since(started))
				}
			})
		})
	}
}
