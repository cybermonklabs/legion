package envoyops

import (
	"context"
	"errors"

	"github.com/sjawhar/envoy/agentsocket"
	"github.com/sjawhar/envoy/internal/writeoutcome"
	"github.com/sjawhar/envoy/listenerclient"
)

type permit struct {
	o      *Ops
	pinned resolved
	client *listenerclient.Caller
	ended  error
}

type cleared struct {
	resolved resolved
	key      string
	grant    bool
}

func (o *Ops) writePermit(ctx context.Context) (*permit, error) {
	if o.unknownIdentity() {
		return nil, o.identityRefusal()
	}
	r, err := o.resolve(ctx)
	if err != nil {
		return nil, err
	}
	if err := registrationRefusal(r); err != nil {
		return nil, err
	}
	return &permit{o: o, pinned: r}, nil
}

func (p *permit) caller(ctx context.Context) (*listenerclient.Caller, error) {
	if p.client == nil {
		client, err := p.o.listener(ctx, p.pinned.detection.Session)
		if err != nil {
			return nil, err
		}
		p.client = client
	}
	return p.client, nil
}

func (p *permit) clear(ctx context.Context, write agentsocket.Write) (cleared, error) {
	if p.ended != nil {
		return cleared{}, p.ended
	}
	if p.o.socket == nil {
		return cleared{resolved: p.pinned, key: write.Key}, nil
	}
	session, err := p.o.socket.Session(ctx)
	if err != nil {
		return cleared{}, p.end(p.o.socketSessionError(err))
	}
	r, err := p.o.detectionOf(ctx, session)
	if err != nil {
		return cleared{}, p.end(err)
	}
	if err := registrationRefusal(r); err != nil {
		return cleared{}, p.end(err)
	}
	out := cleared{resolved: r, key: write.Key}
	if p.o.detection.GoHarness {
		checked, err := agentsocket.CheckWrite(session, write)
		if err != nil {
			return cleared{}, p.redact(err)
		}
		out.key, out.grant = checked.Key, session.TurnMode == "message"
	}
	return out, nil
}

func (p *permit) end(err error) error {
	p.ended = p.redact(err)
	return p.ended
}

func (p *permit) redact(err error) error {
	if p.client == nil {
		return err
	}
	var socket *agentsocket.Error
	var own *Error
	switch {
	case errors.As(err, &socket):
		copied := *socket
		copied.Code, copied.Detail = p.client.Redact(socket.Code), p.client.Redact(socket.Detail)
		return &copied
	case errors.As(err, &own):
		copied := *own
		copied.Detail = p.client.Redact(own.Detail)
		return &copied
	}
	return err
}

func (p *permit) at(ctx context.Context, write agentsocket.Write) context.Context {
	if p.o.socket == nil {
		return ctx
	}
	return listenerclient.WithWritePermit(ctx, func(ctx context.Context) error {
		_, err := p.clear(ctx, write)
		if err == nil {
			return nil
		}
		refusal := &writeoutcome.Refusal{Code: "FAILED", Err: errors.New(err.Error())}
		var socket *agentsocket.Error
		var own *Error
		switch {
		case errors.As(err, &socket):
			refusal.Code, refusal.Status, refusal.Err = socket.Code, socket.Status, errors.New(socket.Detail)
		case errors.As(err, &own):
			refusal.Code, refusal.Err = own.Code, errors.New(own.Detail)
		}
		return refusal
	})
}

func (p *permit) previewed(list listenerclient.SessionsList) listenerclient.SessionsList {
	if p.pinned.socket == nil || !p.o.detection.GoHarness {
		return list
	}
	kept := listenerclient.SessionsList{}
	whole := len(list.Raw) == len(list.Items)
	for i, item := range list.Items {
		if _, err := agentsocket.CheckWrite(*p.pinned.socket, agentsocket.Write{Route: "envoy.send", Destination: item.SessionID}); err != nil {
			continue
		}
		kept.Items = append(kept.Items, item)
		if whole {
			kept.Raw = append(kept.Raw, list.Raw[i])
		}
	}
	kept.Total = len(kept.Items)
	return kept
}

type writeFailure struct {
	err     error
	command string
	target  string
	grant   bool
}

func (f *writeFailure) Error() string { return f.err.Error() }

func (f *writeFailure) Unwrap() error { return f.err }

func failure(err error, command, target string, ready cleared) error {
	if err == nil {
		return nil
	}
	return &writeFailure{err: err, command: command, target: target, grant: ready.grant}
}
