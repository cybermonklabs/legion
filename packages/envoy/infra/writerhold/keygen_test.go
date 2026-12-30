package writerhold

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/seed"
)

const keygenSecret = "projects/holdtest/secrets/" + SigningKeySecret

// The key store's calls, as keygenStore names them.
const (
	readRecord  = "read the annotations"
	readFirst   = "read version 1"
	writeRecord = "write the annotations"
	addKey      = "add the key"
)

// keygenStore is memoryKeys, with each call a run made and when. before answers a call in the
// store's place where it returns an error, and after answers one the store has applied.
type keygenStore struct {
	*memoryKeys
	began         time.Time
	calls         []string
	at            []time.Duration
	before, after func(ctx context.Context, call string) error
}

func newKeygenStore() *keygenStore {
	return &keygenStore{memoryKeys: newMemoryKeys(), began: time.Now()}
}

func (s *keygenStore) call(ctx context.Context, name string, apply func() error) error {
	s.calls, s.at = append(s.calls, name), append(s.at, time.Since(s.began))
	if s.before != nil {
		if err := s.before(ctx, name); err != nil {
			return err
		}
	}
	if err := apply(); err != nil {
		return err
	}
	if s.after != nil {
		return s.after(ctx, name)
	}
	return nil
}

func (s *keygenStore) Annotations(ctx context.Context, name string) (held seed.Annotations, err error) {
	err = s.call(ctx, readRecord, func() (err error) { held, err = s.memoryKeys.Annotations(ctx, name); return err })
	return held, err
}

func (s *keygenStore) First(ctx context.Context, name string) (value []byte, err error) {
	err = s.call(ctx, readFirst, func() (err error) { value, err = s.memoryKeys.First(ctx, name); return err })
	return value, err
}

func (s *keygenStore) SetAnnotations(ctx context.Context, name string, a seed.Annotations) error {
	return s.call(ctx, writeRecord, func() error { return s.memoryKeys.SetAnnotations(ctx, name, a) })
}

func (s *keygenStore) Put(ctx context.Context, name string, value []byte) (version string, err error) {
	err = s.call(ctx, addKey, func() (err error) { version, err = s.memoryKeys.Put(ctx, name, value); return err })
	return version, err
}

// annotate writes one annotation as another client of the secret does.
func (s *keygenStore) annotate(t *testing.T, key, value string) {
	t.Helper()
	held, err := s.memoryKeys.Annotations(t.Context(), keygenSecret)
	require.NoError(t, err)
	if held.Values == nil {
		held.Values = map[string]string{}
	}
	held.Values[key] = value
	require.NoError(t, s.memoryKeys.SetAnnotations(t.Context(), keygenSecret, held))
}

func (s *keygenStore) recorded(t *testing.T) map[string]string {
	t.Helper()
	held, err := s.memoryKeys.Annotations(t.Context(), keygenSecret)
	require.NoError(t, err)
	return held.Values
}

// halves are the public half of each version the secret holds.
func (s *keygenStore) halves(t *testing.T) []string {
	t.Helper()
	var halves []string
	for _, value := range s.versions[keygenSecret] {
		seedBytes, err := base64.RawURLEncoding.DecodeString(string(value))
		require.NoError(t, err)
		halves = append(halves, base64.RawURLEncoding.EncodeToString(ed25519.NewKeyFromSeed(seedBytes).Public().(ed25519.PublicKey)))
	}
	return halves
}

// run runs `hold keygen` on s, with s.calls and s.at those of this run alone.
func (s *keygenStore) run(t *testing.T) (code int, stdout, stderr string) {
	t.Helper()
	s.began, s.calls, s.at = time.Now(), nil, nil
	var out, errs bytes.Buffer
	code = Command(t.Context(), []string{actionKeygen, "--signing-key-secret", keygenSecret}, &out, &errs,
		Deps{Keys: func(context.Context) (KeyStore, error) { return s, nil }})
	for _, value := range s.versions[keygenSecret] {
		require.NotContains(t, out.String()+errs.String(), string(value), "keygen printed the private half")
	}
	return code, out.String(), errs.String()
}

// failOnce fails the first of the named calls with err, and passes every other.
func failOnce(name string, err error) func(context.Context, string) error {
	failed := false
	return func(_ context.Context, call string) error {
		if failed || call != name {
			return nil
		}
		failed = true
		return err
	}
}

// neverAnswers holds a call until its run stops waiting for it.
func neverAnswers(ctx context.Context) error {
	<-ctx.Done()
	return ctx.Err()
}

func TestKeygenRecordsThePublicHalfBeforeItAddsTheKey(t *testing.T) {
	t.Parallel()
	s := newKeygenStore()
	s.annotate(t, "owner", "example")
	atTheAdd := ""
	s.before = func(_ context.Context, call string) error {
		if call == addKey {
			atTheAdd = s.recorded(t)[PublicKeyAnnotation]
		}
		return nil
	}
	code, stdout, stderr := s.run(t)
	require.Zero(t, code, stderr)
	require.Equal(t, []string{readRecord, readFirst, writeRecord, addKey, readRecord}, s.calls)
	halves := s.halves(t)
	require.Len(t, halves, 1)
	require.Equal(t, halves[0]+"\n", stdout)
	require.Equal(t, halves[0], atTheAdd, "the public half recorded when the key was added")
	require.Equal(t, map[string]string{"owner": "example", PublicKeyAnnotation: halves[0]}, s.recorded(t))

	code, again, stderr := s.run(t)
	require.Zero(t, code, stderr)
	require.Equal(t, stdout, again, "a rerun prints the same key's public half")
	require.Equal(t, []string{readRecord, readFirst}, s.calls, "a rerun on the recorded key wrote something")
}

func TestKeygenRefusesAVersionOneThatIsNotTheRecordedKey(t *testing.T) {
	t.Parallel()
	other := base64.RawURLEncoding.EncodeToString(ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize)).Public().(ed25519.PublicKey))
	for _, row := range []struct {
		name, want string
		arrange    func(t *testing.T, s *keygenStore)
	}{
		{"no recorded half", "records no public half", func(*testing.T, *keygenStore) {}},
		{"another key's half", "records another key's public half", func(t *testing.T, s *keygenStore) { s.annotate(t, PublicKeyAnnotation, other) }},
		{"a version 1 that cannot be read", "FailedPrecondition", func(t *testing.T, s *keygenStore) {
			s.annotate(t, PublicKeyAnnotation, s.halves(t)[0])
			s.before = failOnce(readFirst, errors.New("access-secret-version failed: FailedPrecondition"))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newKeygenStore()
			value := bytes.Repeat([]byte{7}, ed25519.SeedSize)
			_, err := s.memoryKeys.Put(t.Context(), keygenSecret, []byte(base64.RawURLEncoding.EncodeToString(value)))
			require.NoError(t, err)
			row.arrange(t, s)
			before := s.recorded(t)
			code, stdout, stderr := s.run(t)
			require.NotZero(t, code)
			require.Contains(t, stderr, row.want)
			require.Contains(t, stderr, "nothing was written")
			require.Empty(t, stdout, "keygen printed a public half that no record names")
			require.Equal(t, []string{readRecord, readFirst}, s.calls)
			require.Equal(t, before, s.recorded(t))
			require.Len(t, s.versions[keygenSecret], 1)
		})
	}
}

func TestKeygenRunAgainFinishesARunThatStopped(t *testing.T) {
	t.Parallel()
	t.Run("before its add", func(t *testing.T) {
		t.Parallel()
		s := newKeygenStore()
		s.before = failOnce(addKey, errors.New("the run stopped here"))
		code, _, _ := s.run(t)
		require.NotZero(t, code)
		stopped := s.recorded(t)[PublicKeyAnnotation]
		require.NotEmpty(t, stopped)
		require.Empty(t, s.versions[keygenSecret])

		code, _, stderr := s.run(t)
		require.Zero(t, code, stderr)
		halves := s.halves(t)
		require.Len(t, halves, 1)
		require.NotEqual(t, stopped, halves[0])
		require.Equal(t, halves[0], s.recorded(t)[PublicKeyAnnotation])
	})
	t.Run("after its add, on a store that answers nothing more", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := newKeygenStore()
			s.after = func(ctx context.Context, call string) error {
				if call != addKey {
					return nil
				}
				return neverAnswers(ctx)
			}
			code, _, _ := s.run(t)
			require.NotZero(t, code)
			require.Equal(t, keygenDeadline, time.Since(s.began))
			require.Equal(t, addKey, s.calls[len(s.calls)-1], "the run called the store again past its deadline")

			s.after = nil
			code, stdout, stderr := s.run(t)
			require.Zero(t, code, stderr)
			require.Equal(t, []string{readRecord, readFirst}, s.calls)
			require.Equal(t, s.halves(t)[0]+"\n", stdout)
		})
	})
}

func TestKeygenReadsARecordWhoseWriteFailed(t *testing.T) {
	t.Parallel()
	lost := errors.New("update-secret failed: Unavailable")
	for _, row := range []struct {
		name    string
		arrange func(t *testing.T, s *keygenStore)
		added   bool
		calls   []string
	}{
		{"the write landed", func(_ *testing.T, s *keygenStore) { s.after = failOnce(writeRecord, lost) }, true,
			[]string{readRecord, readFirst, writeRecord, readRecord, addKey, readRecord}},
		{"the write did not land", func(_ *testing.T, s *keygenStore) { s.before = failOnce(writeRecord, lost) }, false,
			[]string{readRecord, readFirst, writeRecord, readRecord}},
		{"another run recorded its own half first", func(t *testing.T, s *keygenStore) {
			s.before = func(_ context.Context, call string) error {
				if call == writeRecord {
					s.annotate(t, PublicKeyAnnotation, "another-run")
				}
				return nil
			}
		}, false, []string{readRecord, readFirst, writeRecord, readRecord}},
		{"nor can the record be read", func(_ *testing.T, s *keygenStore) {
			reads := 0
			s.before = func(_ context.Context, call string) error {
				if call == readRecord {
					reads++
				}
				if call == writeRecord || reads > 1 {
					return lost
				}
				return nil
			}
		}, false, []string{readRecord, readFirst, writeRecord, readRecord}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := newKeygenStore()
			row.arrange(t, s)
			code, _, stderr := s.run(t)
			require.Equal(t, row.calls, s.calls)
			if row.added {
				require.Zero(t, code, stderr)
				require.Equal(t, s.halves(t), []string{s.recorded(t)[PublicKeyAnnotation]})
				return
			}
			require.NotZero(t, code)
			require.Contains(t, stderr, "no version was added")
			require.Empty(t, s.versions[keygenSecret])
		})
	}
}

// Two runs that each found no version 1: the one whose key became version 1 must not pass while the
// record names the other's key, since a stand-up commits the recorded half once keygen exits 0.
func TestKeygenFailsWhereAnotherRunRecordedAfterIt(t *testing.T) {
	t.Parallel()
	s := newKeygenStore()
	s.after = func(_ context.Context, call string) error {
		if call == addKey {
			s.annotate(t, PublicKeyAnnotation, "another-run")
		}
		return nil
	}
	code, _, stderr := s.run(t)
	require.NotZero(t, code)
	require.Contains(t, stderr, "another hold keygen")
	require.Len(t, s.versions[keygenSecret], 1)
}

func TestKeygenStopsAtItsDeadlineOnAStoreThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]func(ctx context.Context) error{
		"no answer": neverAnswers,
		"no answer from the platform's token endpoint": func(ctx context.Context) error {
			return fmt.Errorf("%w: %w", seed.ErrNotAdmitted, neverAnswers(ctx))
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newKeygenStore()
				s.before = func(ctx context.Context, _ string) error { return answer(ctx) }
				code, _, _ := s.run(t)
				require.NotZero(t, code)
				require.Equal(t, 60*time.Second, time.Since(s.began))
				require.Equal(t, []string{readRecord}, s.calls)
				require.Empty(t, s.versions[keygenSecret])
			})
		})
	}
}

func TestKeygenWaitsForItsIdentityToBeAdmitted(t *testing.T) {
	t.Parallel()
	t.Run("admitted at the fourth try", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := newKeygenStore()
			var left time.Duration
			s.before = func(ctx context.Context, call string) error {
				if len(s.calls) < 4 {
					return seed.ErrNotAdmitted
				}
				if call == addKey {
					deadline, ok := ctx.Deadline()
					require.True(t, ok)
					left = time.Until(deadline)
				}
				return nil
			}
			code, stdout, stderr := s.run(t)
			require.Zero(t, code, stderr)
			require.Equal(t, s.halves(t)[0]+"\n", stdout)
			require.Equal(t, []time.Duration{0, 15 * time.Second, 30 * time.Second, 45 * time.Second}, s.at[:4])
			require.Equal(t, 60*time.Second, left, "the admitted try has a deadline of its own")
		})
	})
	t.Run("never admitted", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			s := newKeygenStore()
			s.before = func(context.Context, string) error { return seed.ErrNotAdmitted }
			code, _, _ := s.run(t)
			require.NotZero(t, code)
			require.Len(t, s.at, 41, "one try every 15 seconds for 10 minutes")
			require.Equal(t, 10*time.Minute, s.at[40])
			require.Equal(t, 10*time.Minute, time.Since(s.began), "the run waited past its last try")
		})
	})
	for name, answer := range map[string]struct {
		call string
		err  error
	}{
		"another refusal of the first call":     {readRecord, errors.New("get-secret failed: Unauthenticated")},
		"a refusal of a call past the first":    {writeRecord, seed.ErrNotAdmitted},
		"a refusal of the read of version 1":    {readFirst, seed.ErrNotAdmitted},
		"a refusal of the add, the record made": {addKey, seed.ErrNotAdmitted},
	} {
		t.Run(name+" is not tried again", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				s := newKeygenStore()
				s.before = failOnce(answer.call, answer.err)
				code, _, _ := s.run(t)
				require.NotZero(t, code)
				require.Zero(t, time.Since(s.began))
				require.Empty(t, s.versions[keygenSecret])
			})
		})
	}
}
