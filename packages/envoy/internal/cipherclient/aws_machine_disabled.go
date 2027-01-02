//go:build cipher_no_aws

package cipherclient

import (
	"context"
	"errors"
)

func (awsIdentity) Token(context.Context) (string, string, error) {
	return "", "", errors.New("AWS machine identity is unavailable in a cipher_no_aws build")
}
