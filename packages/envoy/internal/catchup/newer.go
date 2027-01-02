package catchup

import (
	"context"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
)

type newerWord struct {
	newer *bool
	id    string
}

func (w newerWord) in(answer native.HeartbeatAnswer) native.HeartbeatAnswer {
	answer.Newer, answer.NewerID = w.newer, w.id
	return answer
}

func asksForNewer(request native.HeartbeatRequest) bool {
	return request.NewerWanted && native.OrderedInstanceID(request.Presence.ClientInstanceID)
}

func (s *Service) newerProcess(p *logins, sid string, request native.HeartbeatRequest) <-chan newerWord {
	heard := make(chan newerWord, 1)
	if !asksForNewer(request) {
		heard <- newerWord{}
		return heard
	}
	since := s.clock.Now().Add(-session.LiveWindow)
	go func() {
		ctx, cancel := clock.WithShownTimeout(s.clock, context.Background(), mailLimit)
		defer cancel()
		id, err := stores.Request(ctx, p.store.Conn, s.requestPlaces, stores.HeartbeatMail, func() (string, error) {
			js, err := jetstream.New(p.store.Conn)
			if err != nil {
				return "", err
			}
			return presence.NewerProcess(ctx, js, sid, request.Presence.ClientInstanceID, since)
		})
		if err != nil {
			s.sayAtTimes("newer_unread", "catch-up cannot tell a program whether a newer copy of it runs", "session", sid, "error", err)
			heard <- newerWord{}
			return
		}
		isNewer := id != ""
		heard <- newerWord{newer: &isNewer, id: id}
	}()
	return heard
}
