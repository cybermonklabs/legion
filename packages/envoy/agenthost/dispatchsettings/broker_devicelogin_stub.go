package dispatchsettings

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

type deviceLoginIdentity struct {
	path      string
	brokerURL string
	held      *hookkit.Held
}

func newDeviceLoginIdentity(path, brokerURL string, held *hookkit.Held) *deviceLoginIdentity {
	return &deviceLoginIdentity{path: path, brokerURL: brokerURL, held: held}
}

func (d *deviceLoginIdentity) read(context.Context) (subjectToken, error) {
	return subjectToken{}, errors.New("the device login is not ported yet")
}

func (d *deviceLoginIdentity) describe() string { return "this machine's device login" }

func (d *deviceLoginIdentity) spend(ctx context.Context, leastLife time.Duration, trade func(subjectToken) error) error {
	subject, err := d.read(ctx)
	if err != nil {
		return err
	}
	return trade(subject)
}

func (d *deviceLoginIdentity) key() (*dpopKey, error) {
	return nil, errors.New("the device login is not ported yet")
}

func (d *deviceLoginIdentity) thumbprint() (string, error) {
	return "", errors.New("the device login is not ported yet")
}

func deviceLoginSessionName(thumbprint string) string { return "device-" + thumbprint }
