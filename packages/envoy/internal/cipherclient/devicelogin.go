package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"net/http"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
)

const (
	IdentityDeviceLogin = "device-login"
	DeviceLoginFileVar  = "AGENT_SECRETS_DEVICE_LOGIN_FILE"
)

var errDeviceLoginSkeleton = errors.New("device login: skeleton")

// DeviceLoginIdentity is this machine's device login, kept in the file DeviceLoginFile names.
type DeviceLoginIdentity struct {
	path   string
	broker cipheraddr.Address
	http   *http.Client
}

// DeviceLoginFile is the path of the device login: DeviceLoginFileVar, else
// $HOME/.config/legion/device-login.json.
func DeviceLoginFile(getenv func(string) string) (string, error) {
	return "", errDeviceLoginSkeleton
}

// NewDeviceLoginIdentity checks brokerURL and reads nothing.
func NewDeviceLoginIdentity(path string, brokerURL cipheraddr.Address, client *http.Client) (*DeviceLoginIdentity, error) {
	return nil, errDeviceLoginSkeleton
}

// DeviceLoginSessionName is the session a device login's trade names when its caller names none.
func DeviceLoginSessionName(thumbprint string) string { return "" }

func (d *DeviceLoginIdentity) Describe() string { return "" }

func (d *DeviceLoginIdentity) Token(ctx context.Context) (string, string, error) {
	return "", "", errDeviceLoginSkeleton
}

func (d *DeviceLoginIdentity) Spend(ctx context.Context, leastLife time.Duration, trade func(subject, subjectType string) error) error {
	return errDeviceLoginSkeleton
}

// Key is the login's DPoP key, read from its file.
func (d *DeviceLoginIdentity) Key() (*ecdsa.PrivateKey, error) { return nil, errDeviceLoginSkeleton }

// Thumbprint is the JWK thumbprint of Key.
func (d *DeviceLoginIdentity) Thumbprint() (string, error) { return "", errDeviceLoginSkeleton }
