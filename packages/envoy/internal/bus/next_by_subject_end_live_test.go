//go:build natslive

package bus

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// NextBySubject answers ErrNoMessage only for an end that the stream's leader shows. A server that
// cannot read a message answers "no message" for it, which the test's answer in the leader's place
// stands for. Each row reads the second or the last of three messages on a filter, or past the last,
// and names each message get the call makes: next from the sequence, or last for the filter's newest.
func TestNextBySubjectAnswersNoMessageOnlyWhereTheLeaderShowsTheEnd(t *testing.T) {
	t.Parallel()
	const filter = "scan.mailbox.*"
	unanswered := errors.New("the leader did not answer")
	type stored struct {
		js            jetstream.JetStream
		stream        string
		second, third uint64
	}
	remove := func(t *testing.T, s stored, seqs ...uint64) {
		t.Helper()
		stream, err := s.js.Stream(testwait.Context(t), s.stream)
		if err != nil {
			t.Fatalf("open stream %s: %v", s.stream, err)
		}
		for _, seq := range seqs {
			if err := stream.DeleteMsg(testwait.Context(t), seq); err != nil {
				t.Fatalf("delete the message at %d: %v", seq, err)
			}
		}
	}
	none := func() (SubjectMessage, error) { return SubjectMessage{}, ErrNoMessage }
	for _, row := range []struct {
		name string
		from func(s stored) uint64
		// answer answers the get number n of its kind, counting from 1.
		answer func(t *testing.T, s stored, kind string, n int, leader func() (SubjectMessage, error)) (SubjectMessage, error)
		want   func(s stored) uint64
		err    error
		gets   []string
	}{
		{
			name: "past_the_last_message",
			from: func(s stored) uint64 { return s.third + 1 },
			err:  ErrNoMessage, gets: []string{"next", "last"},
		},
		{
			name: "a_message_missed_once",
			answer: func(_ *testing.T, _ stored, kind string, n int, leader func() (SubjectMessage, error)) (SubjectMessage, error) {
				if kind == "next" && n == 1 {
					return none()
				}
				return leader()
			},
			want: func(s stored) uint64 { return s.second }, gets: []string{"next", "last", "next"},
		},
		{
			name: "a_message_missed_twice",
			answer: func(_ *testing.T, _ stored, kind string, _ int, leader func() (SubjectMessage, error)) (SubjectMessage, error) {
				if kind == "next" {
					return none()
				}
				return leader()
			},
			err: ErrUnreadableSubject, gets: []string{"next", "last", "next", "last"},
		},
		{
			name: "the_last_message_missed_twice",
			from: func(s stored) uint64 { return s.third },
			answer: func(_ *testing.T, _ stored, kind string, _ int, leader func() (SubjectMessage, error)) (SubjectMessage, error) {
				if kind == "next" {
					return none()
				}
				return leader()
			},
			err: ErrUnreadableSubject, gets: []string{"next", "last", "next", "last"},
		},
		{
			name: "every_message_missed",
			answer: func(*testing.T, stored, string, int, func() (SubjectMessage, error)) (SubjectMessage, error) {
				return none()
			},
			err: ErrUnreadableSubject, gets: []string{"next", "last", "next", "last"},
		},
		{
			name: "no_message_left_on_the_filter",
			answer: func(t *testing.T, s stored, kind string, n int, leader func() (SubjectMessage, error)) (SubjectMessage, error) {
				if kind == "next" && n == 1 {
					remove(t, s, s.second-1, s.second, s.third)
				}
				return leader()
			},
			err: ErrNoMessage, gets: []string{"next", "last"},
		},
		{
			name: "the_newest_message_left_after_the_first_look_at_the_end",
			answer: func(t *testing.T, s stored, kind string, n int, leader func() (SubjectMessage, error)) (SubjectMessage, error) {
				if kind == "next" && n == 1 {
					return none()
				}
				if kind == "next" {
					remove(t, s, s.second, s.third)
				}
				return leader()
			},
			err: ErrNoMessage, gets: []string{"next", "last", "next", "last"},
		},
		{
			name: "a_failed_read_of_the_newest_message",
			answer: func(_ *testing.T, _ stored, kind string, _ int, _ func() (SubjectMessage, error)) (SubjectMessage, error) {
				if kind == "next" {
					return none()
				}
				return SubjectMessage{}, unanswered
			},
			err: unanswered, gets: []string{"next", "last"},
		},
		{
			name: "a_failed_read_of_the_index",
			answer: func(t *testing.T, s stored, kind string, _ int, _ func() (SubjectMessage, error)) (SubjectMessage, error) {
				if kind == "last" {
					if err := s.js.DeleteStream(testwait.Context(t), s.stream); err != nil {
						t.Fatalf("delete stream %s: %v", s.stream, err)
					}
				}
				return none()
			},
			err: ErrNoStream, gets: []string{"next", "last"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			const stream = "SUBJECT_NEXT_END"
			client, js := subjectStream(t, stream, "scan.>")
			s := stored{js: js, stream: stream}
			storeMessage(t, js, "scan.mailbox.a", nil, "first")
			s.second = storeMessage(t, js, "scan.mailbox.b", nil, "second")
			s.third = storeMessage(t, js, "scan.mailbox.a", nil, "third")
			storeMessage(t, js, "scan.other", nil, "outside the filter")
			var gets []string
			client.AnswerStreamReadsForTest(func(read StreamRead, leader func() (SubjectMessage, error)) (SubjectMessage, error) {
				kind := "next"
				if read.Seq == 0 {
					kind = "last"
				}
				gets = append(gets, kind)
				if row.answer == nil {
					return leader()
				}
				n := 0
				for _, get := range gets {
					if get == kind {
						n++
					}
				}
				return row.answer(t, s, kind, n, leader)
			})
			from := s.second
			if row.from != nil {
				from = row.from(s)
			}
			message, err := client.NextBySubject(testwait.Context(t), stream, filter, from)
			switch {
			case row.err == nil && (err != nil || message.Sequence != row.want(s)):
				t.Errorf("NextBySubject(%s, %d) = %d, %v; want the message at %d", filter, from, message.Sequence, err, row.want(s))
			case row.err != nil && (!errors.Is(err, row.err) || row.err != ErrNoMessage && errors.Is(err, ErrNoMessage)):
				t.Errorf("NextBySubject(%s, %d) = %d, %v; want %v alone", filter, from, message.Sequence, err, row.err)
			}
			if !slices.Equal(gets, row.gets) {
				t.Errorf("NextBySubject(%s, %d) sent the gets %v, want %v", filter, from, gets, row.gets)
			}
		})
	}
}

// The newest message on ">" is the newest the stream still holds once newer ones have left, on a
// subject of one token and on a longer one alike, and a read on ">" past it ends with ErrNoMessage. A
// stream that holds none, whose last sequence stays, answers ErrNoMessage to both.
func TestTheNewestMessageOnAnySubjectIsTheNewestStillHeld(t *testing.T) {
	t.Parallel()
	for _, storage := range []jetstream.StorageType{jetstream.FileStorage, jetstream.MemoryStorage} {
		for _, row := range []struct {
			name     string
			subjects []string
			// left counts the newest messages that leave the stream.
			left int
		}{
			{name: "the_last_message", subjects: []string{"one", "scan.mailbox.a"}},
			{name: "a_longer_subject_after_a_removal", subjects: []string{"one", "scan.mailbox.a", "scan.b"}, left: 1},
			{name: "a_subject_of_one_token_after_a_removal", subjects: []string{"scan.mailbox.a", "one", "scan.b"}, left: 1},
			{name: "only_longer_subjects", subjects: []string{"scan.a", "scan.mailbox.a", "scan.b", "scan.b"}, left: 2},
			{name: "only_a_subject_of_one_token", subjects: []string{"one", "one", "one"}, left: 1},
			{name: "no_message", subjects: []string{"one", "scan.a"}, left: 2},
		} {
			t.Run(storage.String()+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				const name = "SUBJECT_ANY"
				client, js := streamOn(t, testnats.URL(t), jetstream.StreamConfig{Name: name, Subjects: []string{"one", "scan.>"}, Storage: storage})
				var stored []uint64
				for _, subject := range row.subjects {
					stored = append(stored, storeMessage(t, js, subject, nil, subject))
				}
				ctx := testwait.Context(t)
				stream, err := js.Stream(ctx, name)
				if err != nil {
					t.Fatalf("open stream %s: %v", name, err)
				}
				held := len(stored) - row.left
				for _, seq := range stored[held:] {
					if err := stream.DeleteMsg(ctx, seq); err != nil {
						t.Fatalf("delete the message at %d: %v", seq, err)
					}
				}
				newest, err := client.LastBySubject(ctx, name, ">")
				if held == 0 {
					if !errors.Is(err, ErrNoMessage) {
						t.Errorf("LastBySubject(>) of an emptied stream = %d, %v; want ErrNoMessage", newest.Sequence, err)
					}
				} else if err != nil || newest.Sequence != stored[held-1] || newest.Subject != row.subjects[held-1] {
					t.Errorf("LastBySubject(>) = %s at %d, %v; want %s at %d", newest.Subject, newest.Sequence, err, row.subjects[held-1], stored[held-1])
				}
				read, err := readOn(ctx, client, name, ">")
				if !errors.Is(err, ErrNoMessage) || !slices.Equal(read, stored[:held]) {
					t.Errorf("the read on > read %v, ended with %v; want %v and ErrNoMessage", read, err, stored[:held])
				}
			})
		}
	}
}

// Where the newest message has left, a newer message that the leader cannot read is never passed
// over for an older one on a subject of one token: the newest message on ">" and a read on ">" past
// the older one both answer ErrUnreadableSubject until the message's block opens again.
func TestTheNewestMessageOnAnySubjectIsNotOneBelowAnUnreadableOne(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	const name, long = "SUBJECT_ANY_BLOCK", "scan.block"
	server, uri := testnats.Start(t)
	_, js := streamOn(t, uri, jetstream.StreamConfig{Name: name, Subjects: []string{"one", long}, Storage: jetstream.FileStorage, MaxBytes: 100_000})
	messages := filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", name, "msgs")
	older := storeMessage(t, js, "one", nil, "older")
	var filled []uint64
	for opened := false; !opened; {
		filled = append(filled, storeMessage(t, js, long, nil, string(make([]byte, 10_000))))
		_, err := os.Stat(filepath.Join(messages, "3.blk"))
		opened = err == nil
	}
	// The third block holds the newest message alone, whose removal leaves the newest in the second.
	unreadable, newest := filled[len(filled)-2], filled[len(filled)-1]
	stream, err := js.Stream(testwait.Context(t), name)
	if err != nil {
		t.Fatalf("open stream %s: %v", name, err)
	}
	if err := stream.DeleteMsg(testwait.Context(t), newest); err != nil {
		t.Fatalf("delete the message at %d: %v", newest, err)
	}
	server.Stop(t)
	block := filepath.Join(messages, "2.blk")
	makeUnopenable(t, block)
	server.Start(t)
	client := serverClient(t, uri)
	ctx := testwait.Context(t)
	if below, err := client.LastBySubject(ctx, name, "one"); err != nil || below.Sequence != older {
		t.Fatalf("the message below the unopenable block = %d, %v; want %d, in a block that opens", below.Sequence, err, older)
	}
	if message, err := client.LastBySubject(ctx, name, ">"); !errors.Is(err, ErrUnreadableSubject) {
		t.Errorf("LastBySubject(>) over an unreadable message = %s at %d, %v; want ErrUnreadableSubject", message.Subject, message.Sequence, err)
	}
	if read, err := readOn(ctx, client, name, ">"); !errors.Is(err, ErrUnreadableSubject) || errors.Is(err, ErrNoMessage) {
		t.Errorf("the read on > over an unreadable message ended with %v after %v, want ErrUnreadableSubject", err, read)
	}
	restorePermissions(t, block)
	if message, err := client.LastBySubject(ctx, name, ">"); err != nil || message.Sequence != unreadable {
		t.Errorf("LastBySubject(>) once the block opens = %d, %v; want %d", message.Sequence, err, unreadable)
	}
}

// readOn reads each message on filter from the stream's first by NextBySubject, and answers their
// sequences and the error that ended the read.
func readOn(ctx context.Context, client *Client, stream, filter string) ([]uint64, error) {
	var read []uint64
	for from := uint64(1); ; {
		message, err := client.NextBySubject(ctx, stream, filter, from)
		if err != nil {
			return read, err
		}
		read = append(read, message.Sequence)
		from = message.Sequence + 1
	}
}

// A server whose store holds a block that it cannot open answers "no message" for each message from
// that block on, though a later block holds more. A read of the subject then ends with
// ErrUnreadableSubject after the messages before the block, never with ErrNoMessage, and reads every
// message to its end once the block opens again.
func TestNextBySubjectAnswersAnUnopenableBlockAsUnreadable(t *testing.T) {
	t.Parallel()
	skipAsRoot(t)
	const stream, subject = "SUBJECT_NEXT_BLOCK", "scan.block"
	server, uri := testnats.Start(t)
	_, js := streamOn(t, uri, jetstream.StreamConfig{Name: stream, Subjects: []string{subject}, Storage: jetstream.FileStorage, MaxBytes: 100_000})
	filler := string(make([]byte, 10_000))
	var stored []uint64
	messages := filepath.Join(server.StoreDir(), "jetstream", "$G", "streams", stream, "msgs")
	for block := 1; block < 3; {
		stored = append(stored, storeMessage(t, js, subject, nil, filler))
		if _, err := os.Stat(filepath.Join(messages, fmt.Sprintf("%d.blk", block+1))); err == nil {
			block++
		}
	}
	server.Stop(t)
	block := filepath.Join(messages, "2.blk")
	makeUnopenable(t, block)
	server.Start(t)
	client := serverClient(t, uri)
	ctx := testwait.Context(t)
	newest, err := client.LastBySubject(ctx, stream, subject)
	if err != nil || newest.Sequence != stored[len(stored)-1] {
		t.Fatalf("the newest message = %d, %v; want %d, in a block that opens", newest.Sequence, err, stored[len(stored)-1])
	}

	read, err := readOn(ctx, client, stream, subject)
	if !errors.Is(err, ErrUnreadableSubject) || errors.Is(err, ErrNoMessage) {
		t.Errorf("the read below the unopenable block ended with %v after %v, want ErrUnreadableSubject", err, read)
	}
	if len(read) == 0 || len(read) >= len(stored)-1 || !slices.Equal(read, stored[:len(read)]) {
		t.Errorf("the read below the unopenable block read %v, want the messages of the first block of %v", read, stored)
	}

	restorePermissions(t, block)
	read, err = readOn(ctx, client, stream, subject)
	if !errors.Is(err, ErrNoMessage) || !slices.Equal(read, stored) {
		t.Errorf("the read once the block opens = %v, ended with %v; want %v and ErrNoMessage", read, err, stored)
	}
}
