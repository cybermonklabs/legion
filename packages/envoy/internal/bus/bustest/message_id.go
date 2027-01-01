package bustest

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
)

// StorageMsgID is the id under which a client stores an envelope of the logical id, where the file of
// its message id key (bus.MessageIDKeyFileEnvVar) holds "19" 32 times.
func StorageMsgID(logical string) string {
	named, _ := json.Marshal([2]string{"envelope", logical})
	mac := hmac.New(sha256.New, bytes.Repeat([]byte{0x19}, sha256.Size))
	mac.Write(named)
	return "envoy.storage.v1." + hex.EncodeToString(mac.Sum(nil))
}
