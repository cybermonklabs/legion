package bus

import (
	"context"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
)

// NewAttempt opens a non-reconnecting client with this client's URLs, credential and dial settings.
// The caller owns the returned client and closes it after its accepted work has joined.
// Environment-selected credentials have fresh keeper state; WithCredential reuses its supplied pair.
// A disconnect, close, credential keeper exit or canceled ctx permanently ends the client.
func (c *Client) NewAttempt(ctx context.Context) (*Client, error) {
	attempt, cancel := context.WithCancel(ctx)
	opts := c.attemptOptions
	name, private := strings.CutSuffix(opts.name, PrivacyRequiredSuffix)
	opts.name = name + " attempt"
	if private {
		opts.name += PrivacyRequiredSuffix
	}
	opts.background = false
	opts.singleConnection = true
	opts.startContext = attempt
	opts.endAttempt = cancel
	credential, keeper := opts.attemptCredential, opts.credentialKeeper
	if opts.newAttemptCredential != nil {
		var err error
		credential, keeper, err = opts.newAttemptCredential()
		if err != nil {
			cancel()
			return nil, err
		}
	}
	opts.credentialKeeper = keeper
	settings := allOf(opts.connectionSettings(credential), func(o *nats.Options) error {
		o.AllowReconnect = false
		o.MaxReconnect = 0
		o.ReconnectBufSize = -1
		o.RetryOnFailedConnect = false
		o.ReconnectToServerCB = func([]nats.Server, nats.ServerInfo) (*nats.Server, time.Duration) { return nil, 0 }
		return nil
	})
	client, _, err := startClient(c.urls, false, opts, settings, c.dialer, 1, 0)
	if err != nil {
		cancel()
		return nil, err
	}
	if keeper := opts.credentialKeeper; keeper != nil {
		client.attemptKeeperDone = make(chan struct{})
		go func() {
			defer close(client.attemptKeeperDone)
			keeper.Keep(attempt, client.Connection())
			client.stop()
			client.Connection().Close()
		}()
	}
	context.AfterFunc(attempt, client.Close)
	if err := attempt.Err(); err != nil {
		client.Close()
		return nil, err
	}
	return client, nil
}

// Done closes when this client is permanently stopped, including an attempt's connection loss.
func (c *Client) Done() <-chan struct{} { return c.stopCh }
