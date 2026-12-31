//go:build testhooks

package apitest

import (
	"crypto/sha256"
	"encoding/hex"
)

const SessionMoveWatch = "system:serviceaccount:workspaces:move-watch"

func MoveProofHash(proof string) string {
	sum := sha256.Sum256([]byte(proof))
	return hex.EncodeToString(sum[:])
}
