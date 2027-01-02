package fanoutcmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/newidentity"
	"github.com/sjawhar/envoy/internal/redact"
	internaltopology "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsconn"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

const secretFileFlag = "--administrator-secret-file"

func recoverClosed(ctx context.Context, o recoverOptions, stdout io.Writer) error {
	closedURLs, openURLs := o.logURLs, o.nativeURLs
	if closedURLs == "" {
		closedURLs, openURLs = openURLs, ""
	}
	servers := &closedServers{streams: map[string]internaltopology.Requester{}}
	defer servers.close()
	if err := servers.open(ctx, closedURLs, o.secretFile); err != nil {
		return fmt.Errorf("nothing is changed: %w", err)
	}
	opened := hub{}
	defer opened.close()
	closed := newidentity.ClosedHub{Closed: servers.streams, Servers: servers.names, Notes: noNotes}
	if openURLs != "" {
		open, err := openLogins(opened, o, openURLs, topology.NativeServers)
		if err != nil {
			return fmt.Errorf("nothing is changed: %w", err)
		}
		defer open.settings.Close()
		closed.Open, closed.Notes = open, opened.standingNotes
	} else if bucket, holds := servers.streams["KV_"+native.FanoutBucket].(*nats.Conn); holds {
		js, err := bucket.JetStream()
		if err != nil {
			return err
		}
		closed.Notes = hub{topology.NativeServers: {conn: bucket, js: js}}.standingNotes
	}
	plan, err := newidentity.ReadClosed(ctx, closed)
	if err != nil {
		return fmt.Errorf("nothing is changed: %w", err)
	}
	return carryOut(ctx, plan, o.write, "nothing is left to do: each store that may change now has its new identity",
		"done: the closed servers may open. Then "+restart, stdout)
}

func noNotes(context.Context) ([]newidentity.Note, error) { return nil, nil }

type closedServers struct {
	conns   []*nats.Conn
	names   []string
	streams map[string]internaltopology.Requester
}

func (c *closedServers) close() {
	for _, conn := range c.conns {
		conn.Close()
	}
}

func (c *closedServers) open(ctx context.Context, urls, secretFile string) error {
	contents, err := os.ReadFile(secretFile)
	if err != nil {
		return fmt.Errorf("%s names a file that could not be read: %w", secretFileFlag, redact.File(err))
	}
	users, err := natslayout.RecoveryUsers()
	if err != nil {
		return err
	}
	for i, url := range strings.Split(urls, ",") {
		isAdmitted := false
		for _, user := range users {
			conn, err := natsconn.Connect(url, connectOptions("", nats.UserInfo(user, strings.TrimSpace(string(contents))))...)
			if errors.Is(err, nats.ErrAuthorization) {
				continue
			}
			if err != nil {
				return fmt.Errorf("the server of address %d gives no answer, and each of the closed servers has to run: %w", i+1, err)
			}
			c.conns = append(c.conns, conn)
			if shown, err := userOf(ctx, conn); err != nil || shown != user {
				return errors.Join(fmt.Errorf("the server of address %d does not say that it admits %s alone, so nothing shows that it is closed", i+1, user), err)
			}
			if !isAdmitted {
				c.names = append(c.names, conn.ConnectedServerName())
			}
			isAdmitted = true
			if i != 0 {
				continue
			}
			if err := c.hold(ctx, conn); err != nil {
				return err
			}
		}
		if !isAdmitted {
			return fmt.Errorf("the server of address %d refuses the administrator: it is not closed, or the secret is that of another recovery", i+1)
		}
	}
	return nil
}

func (c *closedServers) hold(ctx context.Context, conn *nats.Conn) error {
	js, err := jetstream.New(conn)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	listed := js.StreamNames(ctx)
	for stream := range listed.Name() {
		c.streams[stream] = conn
	}
	if err := listed.Err(); err != nil {
		return fmt.Errorf("list the stores of the closed servers: %w", err)
	}
	return nil
}

func userOf(ctx context.Context, conn *nats.Conn) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
	defer cancel()
	reply, err := conn.RequestWithContext(ctx, "$SYS.REQ.USER.INFO", nil)
	if err != nil {
		return "", err
	}
	var answer struct {
		Data struct {
			User string `json:"user"`
		} `json:"data"`
	}
	err = json.Unmarshal(reply.Data, &answer)
	return answer.Data.User, err
}
