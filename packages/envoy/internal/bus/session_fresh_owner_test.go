package bus

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARecordNamingAnotherSessionsConsumerNeverHandsItToItsKey(t *testing.T) {
	t.Parallel()
	owner, consumers, store := freshSessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const victim, forger = "ses_a_owner", "ses_v_forger"
	publishStored(t, owner, contracts.LegacyAgentSubject(victim), "for the victim")
	victimSubjects := []string{contracts.LegacyAgentSubject(victim)}
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.Ensure(ctx, victim, victimSubjects, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	filters := func() []string {
		t.Helper()
		var info *jetstream.ConsumerInfo
		if err := madeAgainOnceBack(ctx, func() (err error) {
			info, err = consumers.info(ctx, start.Name)
			return err
		}); err != nil {
			t.Fatalf("read %s: %v", start.Name, err)
		}
		return slices.Clone(info.Config.FilterSubjects)
	}
	victimFilters := filters()

	if _, err := store.Write(ctx, forger, consumernames.Record{Current: start.Name, Start: 1}, 0); err != nil {
		t.Fatal(err)
	}
	forgerSubjects := []string{contracts.LegacyAgentSubject(forger)}
	for name, call := range map[string]func() error{
		"Ensure": func() error { _, err := consumers.Ensure(ctx, forger, forgerSubjects, 0); return err },
		"UpdateFilter": func() error {
			return consumers.UpdateFilter(ctx, forger, forgerSubjects)
		},
		"RestartAtFloor": func() error {
			_, err := consumers.RestartAtFloor(ctx, forger, forgerSubjects, SessionFence{})
			return err
		},
		"Info": func() error { _, err := consumers.Info(ctx, forger); return err },
		"KeepListed": func() error {
			info, err := consumers.info(ctx, start.Name)
			if err != nil {
				return err
			}
			_, _, err = consumers.KeepListed(ctx, forger, victimSubjects, info)
			return err
		},
		"Delete": func() error { _, err := consumers.Delete(ctx, forger, nil); return err },
	} {
		if err := madeAgainOnceBack(ctx, call); !errors.Is(err, consumernames.ErrMalformedRecord) {
			t.Errorf("%s of the forger's key = %v, want ErrMalformedRecord", name, err)
		}
	}
	if got := filters(); !slices.Equal(got, victimFilters) {
		t.Fatalf("the victim's consumer %s filters %v after the forger's calls, want its own %v", start.Name, got, victimFilters)
	}

	record, _, err := store.Read(ctx, forger)
	if err != nil {
		t.Fatal(err)
	}
	var info *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		info, err = consumers.info(ctx, record.Current)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.update(ctx, forger, record.Current, info, SessionConsumerFilters(forgerSubjects))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got := filters(); slices.Equal(got, victimFilters) {
		t.Fatalf("control: the name-only reader left %s on %v, want the forger's filter", start.Name, got)
	}
}

func TestAPrecreatedCandidateIsAdoptedOnlyAsTheFamilyCreatesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		made    func(*natsgo.ConsumerConfig)
		setting string
	}{
		{name: "an ack policy of all", made: func(c *natsgo.ConsumerConfig) { c.AckPolicy = natsgo.AckAllPolicy }, setting: `ack_policy "all", not "explicit"`},
		{name: "a push deliver subject", made: func(c *natsgo.ConsumerConfig) { c.DeliverSubject = "elsewhere.deliver" }, setting: `deliver_subject "elsewhere.deliver", as a push consumer`},
		{name: "replay at the original rate", made: func(c *natsgo.ConsumerConfig) { c.ReplayPolicy = natsgo.ReplayOriginalPolicy }, setting: `replay_policy "original", not "instant"`},
		{name: "memory storage", made: func(c *natsgo.ConsumerConfig) { c.MemoryStorage = true }, setting: "mem_storage true, not none"},
		{name: "another max waiting", made: func(c *natsgo.ConsumerConfig) { c.MaxWaiting = 1 }, setting: "max_waiting 1, not 512"},
		{name: "explicit acks, another session's filter", made: func(*natsgo.ConsumerConfig) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner, consumers, store := freshSessionConsumersOnStream(t)
			ctx := testwait.Context(t)
			const session, other = "ses_precreated", "ses_someone_else"
			publishStored(t, owner, contracts.LegacyAgentSubject(session), "one")
			const candidate = SessionConsumerNamePrefix + "~PRECREATEDBYAPRINCIPAL"
			foreign := []string{contracts.LegacyAgentSubject(other)}
			made := natsgo.ConsumerConfig{
				Durable:        candidate,
				DeliverPolicy:  natsgo.DeliverByStartSequencePolicy,
				OptStartSeq:    1,
				AckPolicy:      natsgo.AckExplicitPolicy,
				FilterSubjects: foreign,
				Metadata:       map[string]string{consumernames.LogicalMetadataKey: session, SessionIDMetadataKey: session},
			}
			tc.made(&made)
			if _, err := owner.JS().AddConsumer(Stream, &made); err != nil {
				t.Fatal(err)
			}
			op := &consumernames.Op{Kind: consumernames.OpCreate, Owner: "another process", Candidate: candidate, ReservedAt: time.Now().Add(-time.Minute)}
			if _, err := store.Write(ctx, session, consumernames.Record{Start: 1, Op: op}, 0); err != nil {
				t.Fatal(err)
			}
			before, err := owner.JS().ConsumerInfo(Stream, candidate)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(before.Config.FilterSubjects, foreign) {
				t.Fatalf("control: the candidate as made filters %v, want %v", before.Config.FilterSubjects, foreign)
			}

			var start SessionConsumerStart
			err = madeAgainOnceBack(ctx, func() (err error) {
				start, err = consumers.Ensure(ctx, session, []string{contracts.LegacyAgentSubject(session)}, 0)
				return err
			})
			after, infoErr := owner.JS().ConsumerInfo(Stream, candidate)
			if infoErr != nil {
				t.Fatal(infoErr)
			}
			if tc.setting != "" {
				if !errors.Is(err, consumernames.ErrUnexpectedConsumer) || !strings.Contains(err.Error(), candidate) || !strings.Contains(err.Error(), tc.setting) {
					t.Fatalf("Ensure over %s = %+v, %v; want ErrUnexpectedConsumer naming it and %s", candidate, start, err, tc.setting)
				}
				if record := selectionRecord(t, store, session); record.Current != "" {
					t.Fatalf("the refused candidate was published: %+v", record)
				}
				if !reflect.DeepEqual(after.Config, before.Config) {
					t.Fatalf("the refused candidate was changed: %+v, made as %+v", after.Config, before.Config)
				}
				return
			}
			if err != nil || start.Name != candidate {
				t.Fatalf("Ensure = %+v, %v; want %s adopted", start, err, candidate)
			}
			if want := SessionConsumerFilters([]string{contracts.LegacyAgentSubject(session)}); !slices.Equal(after.Config.FilterSubjects, want) {
				t.Fatalf("the adopted candidate filters %v after Ensure, want the session's own %v", after.Config.FilterSubjects, want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the control holds a 3 s quiet window in which its reset candidate must deliver nothing whole, and the load of the parallel tests could hold a whole delivery past it, so the control would pass on a candidate that delivers.
func TestAPrecreatedCandidateThatWouldNotDeliverIsCorrectedOrRefused(t *testing.T) {
	dayAhead := time.Now().Add(24 * time.Hour).UTC()
	for _, tc := range []struct {
		name    string
		made    func(*jetstream.ConsumerConfig)
		refused string
	}{
		{name: "paused a day ahead", made: func(c *jetstream.ConsumerConfig) { c.PauseUntil = &dayAhead }, refused: "pause_until"},
		{name: "max batch 1", made: func(c *jetstream.ConsumerConfig) { c.MaxRequestBatch = 1 }},
		{name: "headers only", made: func(c *jetstream.ConsumerConfig) { c.HeadersOnly = true }},
	} {
		for _, control := range []bool{false, true} {
			name := tc.name
			if control {
				name = "control: today's five-setting reset of one " + tc.name
			}
			t.Run(name, func(t *testing.T) {
				owner, consumers, store := freshSessionConsumersOnStream(t)
				ctx := testwait.Context(t)
				const session = "ses_precreated_updatable"
				subjects := []string{contracts.LegacyAgentSubject(session)}
				filters := SessionConsumerFilters(subjects)
				stored := publishStored(t, owner, subjects[0], "the payload")
				const candidate = SessionConsumerNamePrefix + "~PRECREATEDUPDATABLE"
				made := jetstream.ConsumerConfig{
					Durable:       candidate,
					DeliverPolicy: jetstream.DeliverByStartSequencePolicy,
					OptStartSeq:   1,
					Metadata:      sessionConsumerMetadata(session),
				}
				consumers.applySettings(&made, filters)
				tc.made(&made)
				js, err := jetstream.New(owner.Connection(), testnats.RequestTimeout(t))
				if err != nil {
					t.Fatal(err)
				}
				if _, err := js.CreateConsumer(ctx, Stream, made); err != nil {
					t.Fatal(err)
				}
				if control {
					var info *jetstream.ConsumerInfo
					if err := madeAgainOnceBack(ctx, func() (err error) {
						info, err = consumers.info(ctx, candidate)
						return err
					}); err != nil {
						t.Fatal(err)
					}
					next := info.Config
					consumers.applySettings(&next, filters)
					if err := madeAgainOnceBack(ctx, func() error {
						_, err := consumers.upsert(ctx, candidate, next, "update")
						return err
					}); err != nil {
						t.Fatal(err)
					}
				} else {
					op := &consumernames.Op{Kind: consumernames.OpCreate, Owner: "another process", Candidate: candidate, ReservedAt: time.Now().Add(-time.Minute)}
					if _, err := store.Write(ctx, session, consumernames.Record{Start: 1, Op: op}, 0); err != nil {
						t.Fatal(err)
					}
					var start SessionConsumerStart
					err := madeAgainOnceBack(ctx, func() (err error) {
						start, err = consumers.Ensure(ctx, session, subjects, 0)
						return err
					})
					if tc.refused != "" {
						if !errors.Is(err, consumernames.ErrUnexpectedConsumer) || !strings.Contains(err.Error(), candidate) || !strings.Contains(err.Error(), tc.refused) {
							t.Fatalf("Ensure over a candidate %s = %+v, %v; want ErrUnexpectedConsumer naming it and %s", tc.name, start, err, tc.refused)
						}
						if record := selectionRecord(t, store, session); record.Current != "" {
							t.Fatalf("the refused candidate was published: %+v", record)
						}
						return
					}
					if err != nil || start.Name != candidate {
						t.Fatalf("Ensure = %+v, %v; want %s adopted", start, err, candidate)
					}
				}
				pull := pullSessionNamed(t, consumers, session, candidate)
				if control {
					quiet, cancel := context.WithTimeout(ctx, 3*time.Second)
					defer cancel()
					msg, err := pull.Next(quiet)
					if err == nil && msg.StreamSeq == stored && string(msg.Data) == "the payload" {
						t.Fatalf("control: the five-setting reset of a candidate %s delivered %d %q whole; want nothing whole", tc.name, msg.StreamSeq, msg.Data)
					}
					return
				}
				msg, err := pull.Next(ctx)
				if whole := err == nil && msg.StreamSeq == stored && string(msg.Data) == "the payload"; !whole {
					t.Fatalf("the session's pull of the adopted candidate = %d %q, %v; want %d %q", msg.StreamSeq, msg.Data, err, stored, "the payload")
				}
				var info *jetstream.ConsumerInfo
				if err := madeAgainOnceBack(ctx, func() (err error) {
					info, err = consumers.info(ctx, candidate)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if config := info.Config; config.MaxRequestBatch != 0 || config.HeadersOnly {
					t.Fatalf("the adopted candidate after Ensure: max batch %d, headers only %t; want neither", config.MaxRequestBatch, config.HeadersOnly)
				}
			})
		}
	}
}
