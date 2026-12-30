package cipherclient

import (
	"crypto/ecdsa"
	"time"
)

type deviceLoginRecord struct {
	key               *ecdsa.PrivateKey
	credentialID      string
	refreshToken      string
	expiresAt         time.Time
	broker            string
	accessToken       string
	accessExpiresAt   time.Time
	accessLifeSeconds float64
	dispatchScopes    []string
}

func readDeviceLogin(path string) (deviceLoginRecord, error) {
	return deviceLoginRecord{}, errDeviceLoginSkeleton
}

func saveDeviceLogin(path string, login deviceLoginRecord, held func() (bool, error)) error {
	return errDeviceLoginSkeleton
}
