package logindb

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
)

type readUnderWay struct {
	ctx       context.Context
	questions []string
	goOn      chan error
}

type fakeDatabase struct {
	*Together[string, string]
	connections chan struct{}
	began       chan readUnderWay
	now         string
}

func newFakeDatabase(atOnce int) *fakeDatabase {
	d := &fakeDatabase{connections: make(chan struct{}, 100), began: make(chan readUnderWay, 100), now: "stands"}
	for range cap(d.connections) {
		d.connections <- struct{}{}
	}
	d.Together = &Together[string, string]{atOnce: atOnce, send: func(ctx context.Context, take func() []string) ([]string, error) {
		select {
		case <-d.connections:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		read := readUnderWay{ctx: ctx, questions: take(), goOn: make(chan error, 1)}
		var answers []string
		for _, question := range read.questions {
			answers = append(answers, question+" "+d.now)
		}
		d.began <- read
		select {
		case err := <-read.goOn:
			return answers, err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}
	return d
}

func (d *fakeDatabase) ask(ctx context.Context, questions ...string) (all []chan answered[string]) {
	for _, question := range questions {
		got := make(chan answered[string], 1)
		go func() {
			answer, err := d.Ask(ctx, question)
			got <- answered[string]{answer, err}
		}()
		synctest.Wait()
		all = append(all, got)
	}
	return all
}

func (d *fakeDatabase) requireBegan(t *testing.T, questions ...string) readUnderWay {
	t.Helper()
	synctest.Wait()
	require.NotEmpty(t, d.began, "no read began with %q", questions)
	read := <-d.began
	require.Equal(t, questions, read.questions, "the questions of the read that began")
	return read
}

func requireAnswer(t *testing.T, want string, got chan answered[string]) {
	t.Helper()
	synctest.Wait()
	require.NotEmpty(t, got, "nothing answered %q", want)
	require.Equal(t, answered[string]{answer: want}, <-got)
}

func requireError(t *testing.T, want error, got chan answered[string]) {
	t.Helper()
	synctest.Wait()
	require.NotEmpty(t, got, "nothing answered the error %v", want)
	require.ErrorIs(t, (<-got).err, want)
}

func TestQuestionsThatWaitAtTheSameMomentShareOneRead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newFakeDatabase(1)
		first := d.ask(t.Context(), "a")
		read := d.requireBegan(t, "a")
		waiting := d.ask(t.Context(), "b", "c", "d")
		require.Empty(t, d.began, "a second read began while the one place was taken")
		read.goOn <- nil
		requireAnswer(t, "a stands", first[0])
		d.requireBegan(t, "b", "c", "d").goOn <- nil
		for i, want := range []string{"b stands", "c stands", "d stands"} {
			requireAnswer(t, want, waiting[i])
		}
		alone := d.ask(t.Context(), "e")
		d.requireBegan(t, "e").goOn <- nil
		requireAnswer(t, "e stands", alone[0])
	})
}

func TestNoQuestionGetsTheAnswerOfAReadThatBeganBeforeIt(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newFakeDatabase(1)
		before := d.ask(t.Context(), "pod")
		read := d.requireBegan(t, "pod")
		d.now = "ended"
		after := d.ask(t.Context(), "pod")
		read.goOn <- nil
		requireAnswer(t, "pod stands", before[0])
		synctest.Wait()
		require.Empty(t, after[0], "a question was answered by the read that began before it")
		d.requireBegan(t, "pod").goOn <- nil
		requireAnswer(t, "pod ended", after[0])
	})
	synctest.Test(t, func(t *testing.T) {
		d := newFakeDatabase(2)
		first, other := d.ask(t.Context(), "stop"), d.ask(t.Context(), "stop")
		read, otherRead := d.requireBegan(t, "stop"), d.requireBegan(t, "stop")
		d.now = "ended"
		read.goOn <- nil
		requireAnswer(t, "stop stands", first[0])
		again := d.ask(t.Context(), "stop")
		otherRead.goOn <- nil
		requireAnswer(t, "stop stands", other[0])
		synctest.Wait()
		require.Empty(t, again[0], "who asks again was answered by a read from before that")
		d.requireBegan(t, "stop").goOn <- nil
		requireAnswer(t, "stop ended", again[0])
	})
}

func TestAQuestionWhoseTimeIsOverLeavesTheReadToTheOthers(t *testing.T) {
	t.Parallel()
	const limit = 200 * time.Millisecond
	synctest.Test(t, func(t *testing.T) {
		d := newFakeDatabase(1)
		short, end := context.WithTimeout(t.Context(), limit)
		defer end()
		shorter, endShorter := context.WithTimeout(t.Context(), limit/2)
		defer endShorter()
		began := time.Now()
		leaves := d.ask(short, "a")
		stays := d.ask(t.Context(), "b")
		d.ask(shorter, "c")
		stays = append(stays, d.ask(t.Context(), "d")...)
		read := d.requireBegan(t, "a")
		requireAfterTheLimit := func(got chan answered[string]) {
			t.Helper()
			require.ErrorIs(t, (<-got).err, context.DeadlineExceeded)
			require.Equal(t, limit, time.Since(began))
		}
		requireAfterTheLimit(leaves[0])
		synctest.Wait()
		require.Error(t, read.ctx.Err(), "the read goes on though nobody waits for it")

		read = d.requireBegan(t, "b", "d")
		short, end = context.WithTimeout(t.Context(), limit)
		defer end()
		began = time.Now()
		late := d.ask(short, "e")
		read.goOn <- nil
		requireAnswer(t, "b stands", stays[0])
		requireAnswer(t, "d stands", stays[1])
		requireAfterTheLimit(late[0])
	})
	synctest.Test(t, func(t *testing.T) {
		d := newFakeDatabase(1)
		first := d.ask(t.Context(), "a")
		read := d.requireBegan(t, "a")
		short, end := context.WithTimeout(t.Context(), limit)
		defer end()
		leaves, stays := d.ask(short, "b"), d.ask(t.Context(), "c")
		read.goOn <- nil
		requireAnswer(t, "a stands", first[0])
		read = d.requireBegan(t, "b", "c")
		require.ErrorIs(t, (<-leaves[0]).err, context.DeadlineExceeded)
		synctest.Wait()
		require.NoError(t, read.ctx.Err(), "the read ended though one still waits for it")
		read.goOn <- nil
		requireAnswer(t, "c stands", stays[0])
	})
}

func TestAReadThatHangsHoldsUpNobodyWhereTwoMayBeUnderWay(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newFakeDatabase(2)
		hangs := d.ask(t.Context(), "a")
		read := d.requireBegan(t, "a")
		for _, question := range []string{"b", "c", "d"} {
			other := d.ask(t.Context(), question)
			d.requireBegan(t, question).goOn <- nil
			requireAnswer(t, question+" stands", other[0])
		}
		require.Empty(t, hangs[0])
		read.goOn <- nil
		requireAnswer(t, "a stands", hangs[0])
	})
}

func TestAFailedReadGivesItsErrorToEachQuestionInIt(t *testing.T) {
	t.Parallel()
	lost := errors.New("the connection is lost")
	synctest.Test(t, func(t *testing.T) {
		d := newFakeDatabase(1)
		first := d.ask(t.Context(), "a")
		read := d.requireBegan(t, "a")
		waiting := d.ask(t.Context(), "b", "c")
		read.goOn <- nil
		requireAnswer(t, "a stands", first[0])
		d.requireBegan(t, "b", "c").goOn <- lost
		requireError(t, lost, waiting[0])
		requireError(t, lost, waiting[1])
		next := d.ask(t.Context(), "d")
		d.requireBegan(t, "d").goOn <- nil
		requireAnswer(t, "d stands", next[0])
	})
	synctest.Test(t, func(t *testing.T) {
		none, connected := make(chan struct{}), false
		questions := &Together[string, string]{atOnce: 1, send: func(_ context.Context, take func() []string) ([]string, error) {
			if !connected {
				<-none
				return nil, lost
			}
			return take(), nil
		}}
		d := &fakeDatabase{Together: questions}
		waiting := d.ask(t.Context(), "a", "b")
		close(none)
		requireError(t, lost, waiting[0])
		requireError(t, lost, waiting[1])
		connected = true
		requireAnswer(t, "c", d.ask(t.Context(), "c")[0])
	})
}

func TestAConnectionThatHangsHoldsUpNobodyOnceAPlaceIsFree(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		goOn, tries := make(chan struct{}), 0
		d := &fakeDatabase{Together: &Together[string, string]{atOnce: 2, send: func(ctx context.Context, take func() []string) ([]string, error) {
			tries++
			switch tries {
			case 1:
				questions := take()
				<-goOn
				return questions, nil
			case 2:
				<-ctx.Done()
				return nil, ctx.Err()
			}
			return take(), nil
		}}}
		first := d.ask(t.Context(), "a")
		short, end := context.WithCancel(t.Context())
		defer end()
		waiting := d.ask(short, "b", "c")
		close(goOn)
		requireAnswer(t, "a", first[0])
		for _, question := range []string{"d", "e"} {
			requireAnswer(t, question, d.ask(t.Context(), question)[0])
		}
		end()
		requireError(t, context.Canceled, waiting[0])
		requireError(t, context.Canceled, waiting[1])
	})
}

func TestQuestionsJoinAReadThatWaitsForItsConnection(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		d := newFakeDatabase(1)
		d.connections = make(chan struct{}, 1)
		short, end := context.WithCancel(t.Context())
		gaveUp := d.ask(short, "a", "b")
		end()
		requireError(t, context.Canceled, gaveUp[0])
		requireError(t, context.Canceled, gaveUp[1])
		waiting := d.ask(t.Context(), "c", "d", "e")
		require.Empty(t, d.began)
		d.connections <- struct{}{}
		d.requireBegan(t, "c", "d", "e").goOn <- nil
		for i, want := range []string{"c stands", "d stands", "e stands"} {
			requireAnswer(t, want, waiting[i])
		}
	})
}
