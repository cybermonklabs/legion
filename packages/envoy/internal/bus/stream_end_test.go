package bus

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestAnOldAnswerIsToldFromARealLossByWhenAMessageWasStored(t *testing.T) {
	t.Parallel()
	answered := time.Date(2026, 9, 3, 12, 0, 0, 0, time.UTC)
	type answer struct {
		first, last uint64
		epoch       int64
		copies      int
		place       StreamPlace
		read        uint64
		storedAfter time.Duration
		lastAfter   time.Duration
		start       uint64
		wentBack    bool
		old         bool
	}
	at := func(start, handed uint64) StreamPlace { return StreamPlace{Start: start, Handed: handed, Epoch: 7} }
	for _, row := range []struct {
		name    string
		quiet   time.Duration
		answers []answer
	}{
		{name: "a message stored 4 s after the first answer can be from before it, by another server's clock", answers: []answer{
			{first: 1, last: 10, epoch: 7, copies: 3, place: at(21, 20), old: true},
			{first: 1, last: 12, epoch: 7, copies: 3, place: at(21, 20), read: 12, storedAfter: 4 * time.Second, old: true},
			{first: 1, last: 30, epoch: 7, copies: 3, place: at(21, 20), read: 20, storedAfter: 4 * time.Second, start: 21},
		}},
		{name: "a message stored 10 s after it is a real loss", answers: []answer{
			{first: 1, last: 10, epoch: 7, copies: 3, place: at(21, 20), old: true},
			{first: 3, last: 12, epoch: 7, copies: 3, place: at(21, 20), read: 12, storedAfter: 10 * time.Second, start: 3, wentBack: true},
		}},
		{name: "an end that passed the position after a real loss moves the start back too", answers: []answer{
			{first: 1, last: 10, epoch: 7, copies: 3, place: at(21, 20), old: true},
			{first: 1, last: 30, epoch: 7, copies: 3, place: at(21, 20), read: 20, storedAfter: 10 * time.Second, start: 1, wentBack: true},
		}},
		{name: "the messages before the position stay handled where the stream never ended before it", answers: []answer{
			{first: 1, last: 22, epoch: 7, copies: 3, place: at(21, 25), old: true},
			{first: 1, last: 30, epoch: 7, copies: 3, place: at(21, 25), read: 25, storedAfter: 10 * time.Second, start: 21, wentBack: true},
		}},
		{name: "one end before the position is enough to move the start back, though a later one passed it", answers: []answer{
			{first: 1, last: 10, epoch: 7, copies: 3, place: at(21, 25), old: true},
			{first: 1, last: 22, epoch: 7, copies: 3, place: at(21, 25), read: 22, storedAfter: 4 * time.Second, old: true},
			{first: 1, last: 30, epoch: 7, copies: 3, place: at(21, 25), read: 25, storedAfter: 10 * time.Second, start: 1, wentBack: true},
		}},
		{name: "the messages before the position are new ones where the stream was created again", answers: []answer{
			{first: 1, last: 22, epoch: 7, copies: 3, place: StreamPlace{Start: 21, Handed: 25}, old: true},
			{first: 1, last: 30, epoch: 8, copies: 3, place: StreamPlace{Start: 21, Handed: 25}, read: 25, storedAfter: 10 * time.Second, start: 1, wentBack: true},
		}},
		{name: "another position starts another comparison", answers: []answer{
			{first: 1, last: 10, epoch: 7, copies: 3, place: at(21, 20), old: true},
			{first: 1, last: 30, epoch: 7, copies: 3, place: at(26, 25), start: 26},
			{first: 1, last: 30, epoch: 7, copies: 3, place: at(21, 20), start: 21},
		}},
		{name: "an empty stream that lost all is still behind", answers: []answer{
			{first: 0, last: 0, epoch: 7, copies: 3, place: at(21, 20), old: true},
			{first: 0, last: 0, epoch: 7, copies: 3, place: at(21, 20), old: true},
		}},
		{name: "one copy decides at once", answers: []answer{
			{first: 1, last: 10, epoch: 7, copies: 1, place: at(21, 20), start: 1, wentBack: true},
		}},
		{name: "an earlier creation time is an old answer, whatever its end", answers: []answer{
			{first: 1, last: 90, epoch: 6, copies: 3, place: at(21, 20), old: true},
			{first: 1, last: 30, epoch: 7, copies: 3, place: at(21, 20), read: 20, storedAfter: -time.Hour, start: 21},
		}},
		{name: "an earlier creation time of a stream that goes on is a real loss", answers: []answer{
			{first: 1, last: 90, epoch: 6, copies: 3, place: at(21, 20), lastAfter: -time.Hour, old: true},
			{first: 1, last: 91, epoch: 6, copies: 3, place: at(21, 20), lastAfter: 4 * time.Second, old: true},
			{first: 1, last: 92, epoch: 6, copies: 3, place: at(21, 20), lastAfter: 10 * time.Second, start: 1, wentBack: true},
		}},
		{name: "an earlier creation time stays an old answer though the stream that exists now grew past its end", answers: []answer{
			{first: 1, last: 90, epoch: 6, copies: 3, place: at(21, 20), lastAfter: -time.Hour, old: true},
			{first: 1, last: 90, epoch: 6, copies: 3, place: at(21, 20), lastAfter: -time.Hour, storedAfter: 30 * time.Second, old: true},
			{first: 1, last: 120, epoch: 7, copies: 3, place: at(21, 20), read: 20, storedAfter: -time.Hour, start: 21},
		}},
		{name: "an earlier creation time of a stream that stores nothing more stays an old answer", answers: []answer{
			{first: 1, last: 90, epoch: 6, copies: 3, place: at(21, 20), old: true},
			{first: 1, last: 90, epoch: 6, copies: 3, place: at(21, 20), lastAfter: -time.Hour, old: true},
			{first: 1, last: 90, epoch: 5, copies: 3, place: at(21, 20), lastAfter: -time.Hour, old: true},
		}},
		{name: "an earlier creation time is compared on while the position moves", answers: []answer{
			{first: 1, last: 90, epoch: 6, copies: 3, place: at(21, 20), old: true},
			{first: 1, last: 95, epoch: 6, copies: 3, place: at(26, 25), lastAfter: 10 * time.Second, start: 1, wentBack: true},
		}},
		{name: "the stream's own answer after two from an earlier creation is no loss where the position moved between them", answers: []answer{
			{first: 1, last: 90, epoch: 6, copies: 3, place: at(21, 20), old: true},
			{first: 1, last: 90, epoch: 6, copies: 3, place: at(26, 25), lastAfter: -time.Hour, old: true},
			{first: 1, last: 30, epoch: 7, copies: 3, place: at(26, 25), storedAfter: 8 * time.Second, start: 26},
		}},
		{name: "an earlier creation time is settled where nothing was handed out yet", answers: []answer{
			{first: 1, last: 90, epoch: 6, copies: 3, place: at(1, 0), old: true},
			{first: 1, last: 91, epoch: 6, copies: 3, place: at(1, 0), lastAfter: 10 * time.Second, start: 1, wentBack: true},
		}},
		{name: "an end that has not moved for two minutes is the stream's own where the caller asks for that", quiet: 2 * time.Minute, answers: []answer{
			{first: 1, last: 10, epoch: 7, copies: 3, place: at(21, 20), old: true},
			{first: 1, last: 10, epoch: 7, copies: 3, place: at(21, 20), read: 10, storedAfter: -time.Hour, old: true},
			{first: 1, last: 10, epoch: 7, copies: 3, place: at(21, 20), start: 1, wentBack: true},
		}},
		{name: "an end that moves on, or falls back, is asked again two minutes after it last grew", quiet: 2 * time.Minute, answers: []answer{
			{first: 1, last: 10, epoch: 7, copies: 3, place: at(21, 20), old: true},
			{first: 1, last: 12, epoch: 7, copies: 3, place: at(21, 20), read: 12, storedAfter: -time.Hour, old: true},
			{first: 1, last: 11, epoch: 7, copies: 3, place: at(21, 20), read: 11, storedAfter: -time.Hour, old: true},
			{first: 1, last: 12, epoch: 7, copies: 3, place: at(21, 20), start: 1, wentBack: true},
		}},
		{name: "a quiet end that later covers the position was an old answer", quiet: 2 * time.Minute, answers: []answer{
			{first: 1, last: 10, epoch: 7, copies: 3, place: at(21, 20), old: true},
			{first: 1, last: 10, epoch: 7, copies: 3, place: at(21, 20), read: 10, storedAfter: -time.Hour, old: true},
			{first: 1, last: 30, epoch: 7, copies: 3, place: at(21, 20), read: 20, storedAfter: -time.Hour, start: 21},
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			remembered := OldEnd{Quiet: row.quiet}
			for i, step := range row.answers {
				var read uint64
				start, wentBack, err := remembered.StartAt(t.Context(), step.place,
					NotificationStreamState{FirstSeq: step.first, LastSeq: step.last, Epoch: step.epoch, Replicas: step.copies, Now: answered.Add(time.Duration(i) * time.Minute), LastTime: answered.Add(step.lastAfter)},
					func(_ context.Context, seq uint64) (time.Time, error) {
						read = seq
						return answered.Add(step.storedAfter), nil
					})
				if start != step.start || wentBack != step.wentBack || errors.Is(err, ErrOldStreamEnd) != step.old || (err != nil) != step.old || read != step.read {
					t.Fatalf("answer %d: start %d, went back %t, message read %d, error %v; want start %d, went back %t, message read %d, an old answer %t",
						i+1, start, wentBack, read, err, step.start, step.wentBack, step.read, step.old)
				}
			}
		})
	}
}
