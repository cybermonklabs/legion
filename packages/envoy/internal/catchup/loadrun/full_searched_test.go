//go:build catchupload

package loadrun

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

const (
	// fullSearchesMost is how many missed copies a writer asks every server for at their first lower number, and how many
	// where it takes the lower one. A search that misses its copy can go on to the end of the mailbox, and the mailbox
	// stands still meanwhile.
	fullSearchesMost = 10
	fullSearchesFor  = 15 * time.Second
	// fullDirectTries is how often a question goes out until each server has answered it: NATS picks one at random. The
	// next one goes out after fullDirectEvery, so that a server that is slow or stands still hides no other one.
	fullDirectTries = 30
	fullDirectEvery = 250 * time.Millisecond

	fullTraceTo = "Nats-Trace-Dest"
	// A trace has an event of this type and kind for each server that the request was handed on to.
	fullTraceEgress = "eg"
	fullTraceRoute  = 1

	fullLastByName  = "the last by name"
	fullNextByName  = "the next by name behind the copy before"
	fullCountByName = "the count for the name"
	fullByNumber    = "the copy by its number"
)

type fullQuestion struct {
	what    string
	request map[string]any
}

// searched asks the leader, and each server by a direct get, what every search finds of target, whose newest copy own
// the leader's search has missed. The one before it has the number before. All questions go out at once, since the
// answers change with the next copy. The rows are all that comes of it: an error is an answer like any other.
func (t *fullTerm) searched(target *fullTarget, finding string, own, before uint64) {
	w := t.w
	ctx, cancel := w.linked(t.ctx, fullSearchesFor)
	defer cancel()
	note := func(server, how, what, answer string, asked time.Time) {
		w.rows.row("searched", asked, target.name, own, finding, server, how, what, strings.ReplaceAll(answer, "\t", " "), int64(time.Since(asked)))
	}
	name := fullMailPrefix + target.name + ".*"
	questions := []fullQuestion{
		{fullLastByName, map[string]any{"last_by_subj": name}},
		{fullNextByName, map[string]any{"next_by_subj": name, "seq": before + 1}},
		{fullByNumber, map[string]any{"seq": own}},
	}
	var asking sync.WaitGroup
	asking.Go(func() {
		asked := time.Now()
		leader, count, err := fullCountOf(ctx, w.nc, name)
		answer := strconv.FormatUint(count, 10)
		if err != nil {
			answer = err.Error()
		}
		note(leader, "leader", fullCountByName, answer, asked)
	})
	for _, each := range questions {
		asking.Go(func() {
			asked := time.Now()
			got, err := fullGet(ctx, w.nc, w.c, each.request)
			switch {
			case errors.Is(err, errPlainNoCopy):
				note("", "leader", each.what, "none", asked)
			case err != nil:
				note("", "leader", each.what, err.Error(), asked)
			default:
				note("", "leader", each.what, fullSays(got.number, w.c.name(int(got.session)), fullFrom(got.log, got.message)), asked)
			}
		})
	}
	// A direct get has no question for the count, but one that asks for a batch says how many more there are.
	for _, each := range append(questions, fullQuestion{fullCountByName, map[string]any{"next_by_subj": name, "batch": 1}}) {
		asking.Go(func() { fullDirectFromEach(ctx, w.nc, each, note) })
	}
	asking.Wait()
}

func fullSays(number uint64, session, from string) string {
	return fmt.Sprintf("%d of %s from %s", number, session, from)
}

// fullDirectFromEach has each server answer question once, as long as ctx allows.
func fullDirectFromEach(ctx context.Context, nc *natsgo.Conn, question fullQuestion, note func(server, how, what, answer string, asked time.Time)) {
	type answered struct {
		server, answer string
		asked          time.Time
		err            error
	}
	began, answers := time.Now(), make(chan answered, fullDirectTries)
	missing, why := []string{plainMember(0), plainMember(1), plainMember(2)}, "no answer from there"
	for tries, open := 0, 0; len(missing) != 0 && ctx.Err() == nil && (tries < fullDirectTries || open != 0); {
		if tries < fullDirectTries {
			tries, open = tries+1, open+1
			asked := time.Now()
			go func() {
				server, answer, err := fullDirect(ctx, nc, question)
				answers <- answered{server, answer, asked, err}
			}()
		}
		select {
		case <-ctx.Done():
		case <-time.After(fullDirectEvery):
		case got := <-answers:
			open--
			if got.err != nil {
				why = got.err.Error()
			} else if i := slices.Index(missing, got.server); i >= 0 {
				note(got.server, "direct", question.what, got.answer, got.asked)
				missing = slices.Delete(missing, i, i+1)
			}
		}
	}
	if len(missing) != 0 {
		note(strings.Join(missing, ","), "direct", question.what, why, began)
	}
}

// fullCountOf is how many copies the leader of the mailbox counts under name.
func fullCountOf(ctx context.Context, nc *natsgo.Conn, name string) (leader string, count uint64, err error) {
	var answer struct {
		State struct {
			Subjects map[string]uint64 `json:"subjects"`
		} `json:"state"`
		Cluster struct {
			Leader string `json:"leader"`
		} `json:"cluster"`
	}
	err = plainAPI(ctx, nc, "STREAM.INFO."+plainMail, map[string]any{"subjects_filter": name}, &answer)
	for _, copies := range answer.State.Subjects {
		count += copies
	}
	return answer.Cluster.Leader, count, err
}

// fullDirect puts question to one of the servers by a direct get, and says which one answered. The answer does not
// name it. So the request asks for NATS's trace, in which each server says which others it handed the request on to: the
// one that handed it to none has answered.
func fullDirect(ctx context.Context, nc *natsgo.Conn, question fullQuestion) (server, answer string, err error) {
	inbox := nc.NewInbox()
	traces, err := nc.SubscribeSync(inbox)
	if err != nil {
		return "", "", err
	}
	defer func() { _ = traces.Unsubscribe() }()
	msg := natsgo.NewMsg("$JS.API.DIRECT.GET." + plainMail)
	msg.Header.Set(fullTraceTo, inbox)
	msg.Data = encodePlain(question.request)
	reply, err := nc.RequestMsgWithContext(ctx, msg)
	if err != nil {
		return "", "", err
	}
	switch status := reply.Header.Get("Status"); {
	case status == "404":
		answer = "none"
	case status != "":
		answer = status + " " + reply.Header.Get("Description")
	case question.what == fullCountByName:
		more, err := strconv.ParseUint(reply.Header.Get("Nats-Num-Pending"), 10, 64)
		if err != nil {
			return "", "", err
		}
		answer = strconv.FormatUint(more+1, 10)
	default:
		number, err := strconv.ParseUint(reply.Header.Get("Nats-Sequence"), 10, 64)
		if err != nil {
			return "", "", err
		}
		session, _, _ := strings.Cut(strings.TrimPrefix(reply.Header.Get("Nats-Subject"), fullMailPrefix), ".")
		answer = fullSays(number, session, reply.Header.Get(fullFromHeader))
	}
	for {
		trace, err := traces.NextMsgWithContext(ctx)
		if err != nil {
			return "", "", fmt.Errorf("%s, and no server says that it gave this answer: %w", answer, err)
		}
		var event struct {
			Server struct {
				Name string `json:"name"`
			} `json:"server"`
			Events []struct {
				Type string `json:"type"`
				Kind int    `json:"kind"`
			} `json:"events"`
		}
		if err := json.Unmarshal(trace.Data, &event); err != nil {
			return "", "", err
		}
		passedOn := false
		for _, each := range event.Events {
			passedOn = passedOn || each.Type == fullTraceEgress && each.Kind == fullTraceRoute
		}
		if !passedOn {
			return event.Server.Name, answer, nil
		}
	}
}
