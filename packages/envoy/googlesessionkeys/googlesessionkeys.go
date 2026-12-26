// Package googlesessionkeys is the contract between a broker and the program that deploys it about
// the public keys that verify the broker's Google session assertions: the pairs a deployment
// configures, the digest that names a key set, and the file projected into the broker's pod.
//
// It imports the standard library alone, because the deploying program is another Go module and
// takes on whatever this package depends on.
package googlesessionkeys

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// Pair is one verification key: the key id assertions carry in their header, and the Cloud KMS key
// version whose public key verifies them. The deployment configures the pairs; the broker never
// lists a key's enabled versions to find them.
type Pair struct {
	Kid        string `json:"kid"`
	KeyVersion string `json:"kms_key_version"`
}

// DigestLength is how much of the hash names a key set. It is a label value in an alert's query
// and a member of the projected file, so it is short enough to read in an incident and long enough
// that two configured key sets do not collide.
const DigestLength = 16

// Ordered is pairs by kid and then key version, the one order a key set is encoded and digested in.
func Ordered(pairs []Pair) []Pair {
	return slices.SortedFunc(slices.Values(pairs), func(a, b Pair) int {
		return cmp.Or(cmp.Compare(a.Kid, b.Kid), cmp.Compare(a.KeyVersion, b.KeyVersion))
	})
}

// Digest names a key set: the first DigestLength characters of the SHA-256 over its Ordered pairs,
// each written as its kid and its key version with a NUL after each. Ordering the written tokens
// instead would give another digest for a kid that holds a NUL.
func Digest(pairs []Pair) string {
	ordered := Ordered(pairs)
	var tokens strings.Builder
	for _, pair := range ordered {
		tokens.WriteString(pair.Kid)
		tokens.WriteByte(0)
		tokens.WriteString(pair.KeyVersion)
		tokens.WriteByte(0)
	}
	sum := sha256.Sum256([]byte(tokens.String()))
	return hex.EncodeToString(sum[:])[:DigestLength]
}

// KeySet is one key set at one destination: the Secret Manager secret its verification keys are
// published to, and their Digest. It takes both to name what a deployment intends, since the same
// keys can move from one destination to another.
type KeySet struct {
	Destination string `json:"destination"`
	Pairs       string `json:"pairs"`
}

var (
	destinationRule = regexp.MustCompile(`^projects/[0-9]+/secrets/[A-Za-z0-9_-]{1,255}$`)
	pinRule         = regexp.MustCompile(`^[1-9][0-9]*$`)
)

// ValidDestination is whether name is a Secret Manager secret as the service answers it, with the
// project's number and not its id. It is a label value in an alert's query, which escapes nothing.
func ValidDestination(name string) bool { return destinationRule.MatchString(name) }

// ValidPin is whether pin is the number of a Secret Manager version. An alias is not: it can move
// after a reviewer approved what it named.
func ValidPin(pin string) bool { return pinRule.MatchString(pin) }

// Deployment is the document a deployment projects into the broker's pod: the commit a receipt
// names, and the key set that deployment intends for each stored secret whose keys it publishes.
// The broker reads it afresh at every publication, because the kubelet rewrites a projected file
// in place under a running pod.
type Deployment struct {
	Commit string `json:"commit"`
	// Publications is the stored secret's name to its intended key set.
	Publications map[string]KeySet `json:"publications"`
}

// ParseDeployment reads a projected file. A member it does not know is refused rather than
// ignored: the file is written by the other program, and a member this one cannot read means the
// two no longer agree on what the file says. So is anything but blanks after the document, which
// would leave open which of two documents the deployment meant.
func ParseDeployment(data []byte) (Deployment, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var deployment Deployment
	if err := decoder.Decode(&deployment); err != nil {
		return Deployment{}, fmt.Errorf("read the projected deployment file: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Deployment{}, errors.New("read the projected deployment file: it holds something after its document")
	}
	return deployment, nil
}

// Marshal is the bytes of the projected file. The deployment program writes these; the broker
// reads them with ParseDeployment.
func (d Deployment) Marshal() ([]byte, error) { return json.Marshal(d) }

// commitRule is the deployment commit both programs accept: the full hash the apply records for
// the checkout it deploys, in the one spelling git prints.
var commitRule = regexp.MustCompile(`^[0-9a-f]{40}$`)

// ValidCommit is whether commit is a deployment commit. A receipt is what a reviewer pins a
// provider change to, so a commit that is empty, abbreviated or uppercase names a deployment
// nobody can look up.
func ValidCommit(commit string) bool { return commitRule.MatchString(commit) }

// ValidKid is whether kid can name a verification key. A blank kid names nothing a verifier can
// select by, and one holding a control character would be ordered differently by a program that
// sorted the digest's tokens instead of its pairs.
func ValidKid(kid string) bool {
	return strings.TrimSpace(kid) != "" && !strings.ContainsFunc(kid, func(r rune) bool {
		return r < 0x20 || r == 0x7f
	})
}

// CryptoKeyOf is the Cloud KMS key a version belongs to, which every version of one destination's
// keys shares: a rotation moves between versions of one key, which is the key the broker signs
// with.
func CryptoKeyOf(version string) string {
	key, _, found := strings.Cut(version, "/cryptoKeyVersions/")
	if !found {
		return version
	}
	return key
}
