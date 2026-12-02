package bus_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
)

// formAnswers stands in for the stream's reads of one subject's two forms (bus.InEitherForm): each
// read answers the form's own message, or nats.ErrMsgNotFound for a form it holds nothing for, or
// the form's error, and the forms read are recorded in order.
type formAnswers struct {
	stored map[string]bus.StoredMessage
	errs   map[string]error
	read   []string
}

func (f *formAnswers) answer(form string) (bus.StoredMessage, error) {
	f.read = append(f.read, form)
	if err, ok := f.errs[form]; ok {
		return bus.StoredMessage{}, err
	}
	if stored, ok := f.stored[form]; ok {
		return stored, nil
	}
	return bus.StoredMessage{}, nats.ErrMsgNotFound
}

func (f *formAnswers) NextStoredMessage(_ context.Context, subject string, _ uint64) (bus.StoredMessage, error) {
	return f.answer(subject)
}

func (f *formAnswers) LastStoredMessage(_ context.Context, subject string) (bus.StoredMessage, error) {
	return f.answer(subject)
}

func (f *formAnswers) FirstStoredMessageSince(_ context.Context, subject string, _ time.Time) (bus.StoredMessage, error) {
	return f.answer(subject)
}

// LastStoredSequence is the newest sequence of a form, 0 for a form that holds nothing, as
// bus.Client.LastStoredSequence answers.
func (f *formAnswers) LastStoredSequence(_ context.Context, subject string) (uint64, error) {
	stored, err := f.answer(subject)
	if errors.Is(err, nats.ErrMsgNotFound) {
		return 0, nil
	}
	return stored.Sequence, err
}

// The either-form readers read a subject's public form and then its private form under any
// project (bus.InEitherForm), one after the other: the next and the first-since answer the lower
// sequence of the two, the last and the last sequence the higher; nats.ErrMsgNotFound only where
// neither form holds a message, where the last sequence is 0 and no error, and the first other
// error in that order as it is. The next-reader ends at a first form that holds a message at the
// sequence it asks from, since nothing can come before it, so the private form is not read.
func TestTheEitherFormReadersAnswerAcrossBothForms(t *testing.T) {
	t.Parallel()
	const subject = "notifications.envoy.kept.role.legion-r"
	forms := bus.InEitherForm(subject)
	public, private := forms[0], forms[1]
	refusedPublic, refusedPrivate := errors.New("public form refused"), errors.New("private form refused")
	at := func(seq uint64) bus.StoredMessage { return bus.StoredMessage{Sequence: seq} }
	ctx := context.Background()
	readers := map[string]func(*formAnswers, uint64) (bus.StoredMessage, error){
		"next": func(f *formAnswers, seq uint64) (bus.StoredMessage, error) {
			return bus.NextInEitherForm(ctx, f, subject, seq)
		},
		"last": func(f *formAnswers, _ uint64) (bus.StoredMessage, error) {
			return bus.LastInEitherForm(ctx, f, subject)
		},
		"first since": func(f *formAnswers, _ uint64) (bus.StoredMessage, error) {
			return bus.FirstInEitherFormSince(ctx, f, subject, time.Unix(0, 0))
		},
		"last sequence": func(f *formAnswers, _ uint64) (bus.StoredMessage, error) {
			last, err := bus.LastSequenceInEitherForm(ctx, f, subject)
			return at(last), err
		},
	}
	for _, row := range []struct {
		name   string
		reader string
		seq    uint64
		stored map[string]bus.StoredMessage
		errs   map[string]error
		want   uint64
		err    error
		read   []string
	}{
		{"the next is the lower sequence", "next", 3, map[string]bus.StoredMessage{public: at(9), private: at(4)}, nil, 4, nil, forms},
		{"the first since is the lower sequence", "first since", 0, map[string]bus.StoredMessage{public: at(9), private: at(4)}, nil, 4, nil, forms},
		{"the last is the higher sequence", "last", 0, map[string]bus.StoredMessage{public: at(4), private: at(9)}, nil, 9, nil, forms},
		{"a form that holds nothing leaves the other's", "last", 0, map[string]bus.StoredMessage{private: at(9)}, nil, 9, nil, forms},
		{"a message at the sequence asked from ends the next's reads", "next", 3, map[string]bus.StoredMessage{public: at(3)}, map[string]error{private: refusedPrivate}, 3, nil, []string{public}},
		{"control: a message past it does not", "next", 3, map[string]bus.StoredMessage{public: at(5)}, map[string]error{private: refusedPrivate}, 0, refusedPrivate, forms},
		{"neither form holding one is not found", "first since", 0, nil, nil, 0, nats.ErrMsgNotFound, forms},
		{"the public form's error comes first", "next", 3, nil, map[string]error{public: refusedPublic, private: refusedPrivate}, 0, refusedPublic, []string{public}},
		{"the private form's error past a public form that holds nothing", "last", 0, nil, map[string]error{private: refusedPrivate}, 0, refusedPrivate, forms},
		{"the last sequence is the higher sequence", "last sequence", 0, map[string]bus.StoredMessage{public: at(4), private: at(9)}, nil, 9, nil, forms},
		{"the last sequence of a form that holds nothing leaves the other's", "last sequence", 0, map[string]bus.StoredMessage{public: at(4)}, nil, 4, nil, forms},
		{"neither form holding one is the last sequence 0", "last sequence", 0, nil, nil, 0, nil, forms},
		{"the public form's error ends the last sequence's reads", "last sequence", 0, map[string]bus.StoredMessage{private: at(9)}, map[string]error{public: refusedPublic}, 0, refusedPublic, []string{public}},
	} {
		t.Run(row.name, func(t *testing.T) {
			answers := &formAnswers{stored: row.stored, errs: row.errs}
			got, err := readers[row.reader](answers, row.seq)
			if !errors.Is(err, row.err) {
				t.Fatalf("%s answered error %v, want %v", row.reader, err, row.err)
			}
			if got.Sequence != row.want {
				t.Fatalf("%s answered sequence %d, want %d", row.reader, got.Sequence, row.want)
			}
			if !slices.Equal(answers.read, row.read) {
				t.Fatalf("%s read %v, want %v", row.reader, answers.read, row.read)
			}
		})
	}
}
