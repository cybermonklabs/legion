package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/natscred"
)

// The variables a process names its NATS credential with: its user's nkey seed, as a file holding
// the seed or as the seed itself, or a service's platform identity token for a hub whose
// connections the auth service admits (internal/cipher/natscallout), as a file holding the token
// (a projected Kubernetes ServiceAccount token) or as the audience this VM's Google identity token
// is minted for. They are exported for what writes a process's environment, and for a caller that
// reads them into a Credential itself (WithCredential).
const (
	NkeySeedFileEnvVar          = "NATS_NKEY_SEED_FILE"
	NkeySeedEnvVar              = "NATS_NKEY_SEED"
	ServiceTokenFileEnvVar      = "NATS_SERVICE_TOKEN_FILE"
	ServiceGoogleAudienceEnvVar = "NATS_SERVICE_GOOGLE_AUDIENCE"
)

// Credential is a NATS credential as the four credential variables (NATS_NKEY_SEED_FILE,
// NATS_NKEY_SEED, NATS_SERVICE_TOKEN_FILE, NATS_SERVICE_GOOGLE_AUDIENCE) name it. A caller that
// read them itself hands one to the bus through WithCredential, so the bus reads none of them;
// otherwise the bus reads the environment into one (environmentCredential). Either goes through
// the one rule of option. The zero value names no credential. fmt and slog print it as the
// variables it was read from alone (String), never the seed or a file's path.
type Credential struct {
	// Seed is the nkey seed the caller read, SeedVariable is the variable it came from
	// (NkeySeedFileEnvVar or NkeySeedEnvVar), and SeedSet reports whether a seed variable was set.
	Seed         string
	SeedVariable string
	SeedSet      bool

	// ServiceTokenFile is the path from NATS_SERVICE_TOKEN_FILE, and ServiceTokenFileSet reports
	// whether that variable was set.
	ServiceTokenFile    string
	ServiceTokenFileSet bool

	// ServiceGoogleAudience is the value from NATS_SERVICE_GOOGLE_AUDIENCE, and
	// ServiceGoogleAudienceSet reports whether that variable was set.
	ServiceGoogleAudience    string
	ServiceGoogleAudienceSet bool

	// seedFile is the file the environment's NATS_NKEY_SEED_FILE names (environmentCredential),
	// which option reads the seed from only once it has refused a second identity, and names in a
	// refusal of what the file holds. Empty, Seed is the seed itself, as a caller hands it; so an
	// empty NATS_NKEY_SEED_FILE is a seed variable set but empty.
	seedFile string
}

// environmentCredential is the Credential that lookup's four credential variables name, for a
// connection handed none: the seed's variable is NATS_NKEY_SEED_FILE when it is set, the file
// winning over NATS_NKEY_SEED as it always has. It opens no file.
func environmentCredential(lookup func(string) (string, bool)) Credential {
	var c Credential
	c.ServiceTokenFile, c.ServiceTokenFileSet = lookup(ServiceTokenFileEnvVar)
	c.ServiceGoogleAudience, c.ServiceGoogleAudienceSet = lookup(ServiceGoogleAudienceEnvVar)
	if file, set := lookup(NkeySeedFileEnvVar); set {
		c.SeedVariable, c.SeedSet, c.seedFile = NkeySeedFileEnvVar, true, file
	} else if seed, set := lookup(NkeySeedEnvVar); set {
		c.Seed, c.SeedVariable, c.SeedSet = seed, NkeySeedEnvVar, true
	}
	return c
}

// option is the nats.Option every connection of a client or Dial applies to present c; nil is no
// credential. A service token (ServiceTokenFileEnvVar, ServiceGoogleAudienceEnvVar) is presented
// through natscred.Service, and its keeper runs beside each connection (keepAlongside); a seed is
// presented as an nkey user (nkey). A process connects as one identity, so a service variable set
// beside any other credential variable is an error naming both, never a choice between them. The
// service token's path is read as it is set, as the environment has always given it, so only an
// empty one is refused as set but empty; the audience and the seed are trimmed, and white space
// alone is refused as set but empty. Neither set is no credential, as every connection was before
// servers required one. No error carries a seed or a token.
func (c Credential) option() (nats.Option, error) {
	if named := c.variables(); len(named) > 1 {
		return nil, fmt.Errorf("%s and %s are both set; a process connects to NATS as one identity, so set one", named[0], named[1])
	}
	switch {
	case c.ServiceTokenFileSet:
		if c.ServiceTokenFile == "" {
			return nil, fmt.Errorf("%s is set but empty", ServiceTokenFileEnvVar)
		}
		reader := natscred.ServiceFile(c.ServiceTokenFile, ServiceTokenFileEnvVar)
		if _, err := reader.Read(); err != nil {
			return nil, err
		}
		return keptService(reader), nil
	case c.ServiceGoogleAudienceSet:
		audience := strings.TrimSpace(c.ServiceGoogleAudience)
		if audience == "" {
			return nil, fmt.Errorf("%s is set but empty", ServiceGoogleAudienceEnvVar)
		}
		return keptService(natscred.ServiceGoogle(audience, ServiceGoogleAudienceEnvVar)), nil
	case c.SeedSet:
		return c.nkey()
	}
	return nil, nil
}

// variables are the credential variables set where c was read: the service token's, the
// audience's, then the seed's (seedVariable). Only the seed's is not a service's, so two or more
// are two identities.
func (c Credential) variables() []string {
	var named []string
	if c.ServiceTokenFileSet {
		named = append(named, ServiceTokenFileEnvVar)
	}
	if c.ServiceGoogleAudienceSet {
		named = append(named, ServiceGoogleAudienceEnvVar)
	}
	if c.SeedSet {
		named = append(named, c.seedVariable())
	}
	return named
}

// seedVariable is the variable c's seed came from, NATS_NKEY_SEED where a caller named none.
func (c Credential) seedVariable() string {
	if c.SeedVariable == "" {
		return NkeySeedEnvVar
	}
	return c.SeedVariable
}

// String names the variables c was read from, as "NATS credential from NATS_NKEY_SEED_FILE", or
// "no NATS credential", and never a value: a %v or %+v of c, or of a value that holds it, prints
// neither the seed nor a file's path.
func (c Credential) String() string {
	named := c.variables()
	if len(named) == 0 {
		return "no NATS credential"
	}
	return "NATS credential from " + strings.Join(named, " and ")
}

// GoString is String, so a %#v of c, or of a value that holds it, prints neither the seed nor a
// file's path either.
func (c Credential) GoString() string {
	return c.String()
}

// LogValue is String, so slog.Any of c writes neither the seed nor a file's path.
func (c Credential) LogValue() slog.Value {
	return slog.StringValue(c.String())
}

// MarshalJSON is String as a JSON string: slog's JSON handler, the one logging.NewCloudHandler
// makes, writes a value that holds c, as envoy-dispatch's boot settings hold theirs, through
// encoding/json, which reads no LogValue inside it.
func (c Credential) MarshalJSON() ([]byte, error) {
	return json.Marshal(c.String())
}

// ConnectsAsStaticUser reports whether a process whose environment lookup reads connects to NATS as
// an nkey user (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED) and with no service token: a user whose grant
// is the hub's own configuration, not the auth service's answer (internal/cipher/natscallout). Such
// a grant holds no call the auth service alone grants, PrivateProjectsBucket's among them, so a
// caller that would make one asks nothing: the server would refuse it.
func ConnectsAsStaticUser(lookup func(string) (string, bool)) bool {
	set := func(name string) bool { _, ok := lookup(name); return ok }
	return (set(NkeySeedFileEnvVar) || set(NkeySeedEnvVar)) && !set(ServiceTokenFileEnvVar) && !set(ServiceGoogleAudienceEnvVar)
}

// keptService is a service's credential read through reader, with its keeper beside each
// connection.
func keptService(reader natscred.TokenReader) nats.Option {
	option, keeper := natscred.Service(reader)
	return allOf(option, keepAlongside(keeper))
}

// keepAlongside runs keeper beside the connection the options it applies to make, from that
// connection's first connect until it closes: the service's keeper reconnects it with a later
// token before the user its current one was admitted as expires, and ends when the connection
// closes, by any path (natscred.Keeper), the discard of a replacement that clears the
// connection's ClosedCB among them (ensureConnWithContext). The ConnectedCB the options already
// hold runs as before.
func keepAlongside(keeper natscred.Keeper) nats.Option {
	return func(o *nats.Options) error {
		connected := o.ConnectedCB
		o.ConnectedCB = func(nc *nats.Conn) {
			go keeper.Keep(context.Background(), nc)
			if connected != nil {
				connected(nc)
			}
		}
		return nil
	}
}

// nkey is the nkey user c's seed names: the trimmed contents of the file the environment's
// NATS_NKEY_SEED_FILE names (seedFile), else the trimmed seed a caller handed or NATS_NKEY_SEED
// holds. A set variable is authoritative: an empty pointer, a missing, unreadable or blank file,
// or a blank seed is an error naming the variable, never a fallback to NATS_NKEY_SEED or to no
// credential (Legion's X_FILE rule, the Legion daemon's config.ReadSecretPointer); so is a seed
// that is not a user nkey seed. A file that could not be read is named by the variable and the
// system's reason alone (redact.File), never by its path or the error's own text, which repeats
// it: the path is where a person who pasted the seed itself put it. A file that was read is named
// by its path too, and a handed seed by its variable alone. No error carries the seed.
// Deploy order: a process gets a seed only after its server has nkey users (the SRE's stage 1, with
// the no_auth_user fallback); a server with no users sends no nonce, and nats.go then refuses the
// nkey ("nats: nkeys not supported by the server") rather than connecting without it.
func (c Credential) nkey() (nats.Option, error) {
	variable := c.seedVariable()
	if c.seedFile == "" {
		seed := strings.TrimSpace(c.Seed)
		if seed == "" {
			return nil, fmt.Errorf("%s is set but empty", variable)
		}
		return nkeyOption(seed, variable)
	}
	contents, err := os.ReadFile(c.seedFile)
	if err != nil {
		return nil, fmt.Errorf("%s names a file that could not be read: %w", variable, redact.File(err))
	}
	seed := strings.TrimSpace(string(contents))
	if seed == "" {
		return nil, fmt.Errorf("%s names %s, which is empty", variable, c.seedFile)
	}
	return nkeyOption(seed, fmt.Sprintf("%s (%s)", variable, c.seedFile))
}

// nkeyOption parses seed as a user nkey seed and returns its nats.Option, naming source and never
// the seed when it is invalid or not a user's.
func nkeyOption(seed, source string) (nats.Option, error) {
	user, err := nkeys.FromSeed([]byte(seed))
	if err != nil {
		return nil, fmt.Errorf("%s does not hold a valid nkey seed: %w", source, err)
	}
	public, err := user.PublicKey()
	if err != nil {
		return nil, fmt.Errorf("%s does not hold a valid nkey seed: %w", source, err)
	}
	if !nkeys.IsValidPublicUserKey(public) {
		return nil, fmt.Errorf("%s holds an nkey seed that is not a user's (public key %s)", source, public)
	}
	return nats.Nkey(public, user.Sign), nil
}

// seedTextLength is an nkey seed's length as nkeys spells it: two prefix bytes, the 32-byte
// ed25519 seed and a CRC-16 checksum, 36 bytes, as unpadded base32.
const seedTextLength = 58

// pqSeedTextLength is a post-quantum nkey seed's length as nkeys v0.5 spells it: four header
// bytes, the 32-byte seed and a CRC-16 checksum, 38 bytes, as unpadded base32 (nkeys v0.5.1
// strkey.go:448, maxEncodedSeedLen).
const pqSeedTextLength = 61

// maxPercentDecodes is how many times HoldsSeed percent-decodes a text: a seed encoded once,
// twice or three times is found, as a URL nested in a URL or a configuration value encodes it, and
// one encoded more often is not.
const maxPercentDecodes = 3

// HoldsSeed reports whether text holds an nkey seed of any type nkeys knows, operator, server,
// cluster, account, user or curve, classical or post-quantum, in any spelling a reader or a decoder
// takes for it. A reader linking nkeys before v0.5, as nats-server 2.15.3 and earlier do, takes
// more spellings of one classical seed than nkeys v0.5.1, this module's, which reads only the
// canonical one, so HoldsSeed decides a classical seed by nkeys v0.4's reading (windowIsSeed); a
// post-quantum seed, which only nkeys v0.5 and later read, by nkeys v0.5.1's (windowIsPQSeed). It
// reads text as runs of base32 letters in either case, in which '.', '-', '_' and whitespace
// continue the run and are dropped from it: so a seed split across DNS labels or grouped by a
// separator is found, and so is one wrapped across lines, which nkeys v0.4 reads. It slides a
// window of each seed length across every run, so a seed inside a longer value or a longer run is
// found, and a padded one too. It reads text again percent-decoded, up to maxPercentDecodes times,
// stopping at a decoding that changes nothing. A window counts only if it is a seed: a seed's
// prefix byte, one of the six types and a matching CRC-16 checksum, which random base32 has about
// one chance in 10^8 of meeting per window, so a value that holds no seed is not taken for one.
//
// Its cost is linear in len(text): at most maxPercentDecodes+1 scans and maxPercentDecodes decoded
// copies, each scan doing constant work per byte and, at most once every three letters (a
// classical window must start 'S', a type letter, then 'A' to 'D'; a post-quantum one 'S', a type
// letter, 'P', 'Q'), a checksum over the window's letters. Every scan reads the whole text, so a
// value whose seed-like windows each decoding rescans costs four scans' worth of checksums.
//
// It is a pure function: no state, no logging, and no allocation but one decoded copy per decoding
// of a text that percent-encodes something, and nkeys' own decode of a post-quantum window whose
// checksum holds. It answers only true or false and never returns or formats text, so a caller
// refuses naming where the text came from, never the text.
func HoldsSeed(text string) bool {
	var work uint64
	return holdsSeed(text, &work)
}

// holdsSeed is HoldsSeed, adding to *work the steps of its scans (seedInRuns), their checksums
// (checksumHolds) and its decodings (percentDecoded), so that a test can bound the growth of that
// count with the input's length (TestHoldsSeedCostIsLinear), which no machine's speed or load
// changes.
func holdsSeed(text string, work *uint64) bool {
	for decodes := 0; ; decodes++ {
		if seedInRuns(text, work) {
			return true
		}
		if decodes == maxPercentDecodes {
			return false
		}
		decoded, changed := percentDecoded(text, work)
		if !changed {
			return false
		}
		text = decoded
	}
}

// seedInRuns reports whether a window of seedTextLength or pqSeedTextLength letters of a base32 run
// of text, read as HoldsSeed says, is an nkey seed, adding to *work one for each pass of its loop,
// each of which reads one byte, and the steps of its checksums.
func seedInRuns(text string, work *uint64) bool {
	// The run's letters, uppercase, the last pqSeedTextLength of them ending at n. When it fills,
	// the last pqSeedTextLength-1 move to its start, so each letter is copied at most once more.
	var run [2 * pqSeedTextLength]byte
	var read uint64
	n := 0
	found := false
	for i := 0; i < len(text) && !found; i++ {
		read++
		c := text[i]
		switch {
		case 'a' <= c && c <= 'z':
			c -= 'a' - 'A'
			fallthrough
		case 'A' <= c && c <= 'Z', '2' <= c && c <= '7':
			if n == len(run) {
				n = copy(run[:], run[n-pqSeedTextLength+1:])
			}
			run[n] = c
			n++
			found = n >= seedTextLength && run[n-seedTextLength] == 'S' &&
				windowIsSeed(run[n-seedTextLength:n], work) ||
				n >= pqSeedTextLength && run[n-pqSeedTextLength] == 'S' &&
					windowIsPQSeed(run[n-pqSeedTextLength:n], work)
		case c == '.', c == '-', c == '_', c == ' ', c == '\t', c == '\r', c == '\n':
			// The run continues across it, and it is not one of the run's letters.
		default:
			n = 0
		}
	}
	clear(run[:])
	*work += read
	return found
}

// windowIsSeed reports whether window, seedTextLength uppercase base32 letters, spells an nkey
// seed as nkeys v0.4's DecodeSeed reads one (v0.4.16 strkey.go:133-192): the base32 decoding of
// the window, whose last two bits it ignores, is a seed's prefix byte, a public prefix byte and 32
// bytes, and its last two bytes are the CRC-16 of the bytes before them. It decides from the letters
// themselves, without decoding the window or allocating. Its first three letters: nkeys v0.4 reads
// a seed's first byte's top five bits as the seed prefix ('S'), its next five as the type ('O',
// 'N', 'C', 'A', 'U' or 'X'), and requires the three after them to be zero, since every type's
// prefix byte is a multiple of eight (v0.4.15 strkey.go:26-48, 172-188), so the third letter is 'A'
// to 'D'; the two bits after those it masks away. Then its checksum over the 34 bytes before it.
// nkeys v0.5.1 also requires those two masked bits and the last two bits to be zero (strkey.go
// decode and decodeSeedRaw), so it refuses a third letter 'B' to 'D' and a last letter other than
// the canonical one, which nkeys v0.4 reads as the same seed: windowIsSeed does not ask it.
func windowIsSeed(window []byte, work *uint64) bool {
	if window[0] != 'S' || strings.IndexByte("ONCAUX", window[1]) < 0 ||
		window[2] < 'A' || window[2] > 'D' {
		return false
	}
	return checksumHolds(window, 34*8, work)
}

// windowIsPQSeed reports whether window, pqSeedTextLength uppercase base32 letters, spells a
// post-quantum nkey seed as nkeys v0.5.1's DecodeSeedWithAlg reads one (strkey.go decodeSeedRaw):
// the seed prefix ('S'), the type ('O', 'N', 'C', 'A', 'U' or 'X'), then the header's 'P', 'Q',
// the algorithm's letter and an 'A' its zero bits spell, and the checksum over the 36 bytes before
// it. Only a window that meets those is decoded by nkeys, which also holds the algorithm to one
// its type may take; nkeys v0.5 is the oldest reader of such a seed, and it reads only the
// canonical spelling.
func windowIsPQSeed(window []byte, work *uint64) bool {
	if window[0] != 'S' || strings.IndexByte("ONCAUX", window[1]) < 0 ||
		window[2] != 'P' || window[3] != 'Q' || window[5] != 'A' || !checksumHolds(window, 36*8, work) {
		return false
	}
	_, alg, seed, err := nkeys.DecodeSeedWithAlg(window)
	clear(seed)
	return err == nil && alg.IsPostQuantum()
}

// crcTable is the CRC-16/XMODEM of each five-bit value, the first 32 entries of nkeys' crc16tab
// (crc16.go:18-22).
var crcTable = [32]uint16{
	0x0000, 0x1021, 0x2042, 0x3063, 0x4084, 0x50a5, 0x60c6, 0x70e7,
	0x8108, 0x9129, 0xa14a, 0xb16b, 0xc18c, 0xd1ad, 0xe1ce, 0xf1ef,
	0x1231, 0x0210, 0x3273, 0x2252, 0x52b5, 0x4294, 0x72f7, 0x62d6,
	0x9339, 0x8318, 0xb37b, 0xa35a, 0xd3bd, 0xc39c, 0xf3ff, 0xe3de,
}

// checksumHolds reports whether the CRC-16/XMODEM of window's first checked bits, as base32 spells
// them, five bits a letter, most significant first, equals the 16 bits after them read as nkeys
// writes it, little-endian (nkeys v0.4.15 strkey.go:132-152). It reads the letters themselves,
// without decoding the window or allocating, and adds to *work one for each step of its loops:
// each whole letter it reads, and each bit it reads alone.
func checksumHolds(window []byte, checked int, work *uint64) bool {
	var crc uint16
	var read uint64
	full := checked / 5
	for _, c := range window[:full] {
		read++
		crc = crc<<5 ^ crcTable[crc>>11^uint16(base32Value(c))]
	}
	for bit := full * 5; bit < checked; bit++ {
		read++
		crc = crc<<1 ^ 0x1021*(crc>>15^bitAt(window, bit))
	}
	var stored uint16
	for bit := checked; bit < checked+16; bit++ {
		read++
		stored = stored<<1 | bitAt(window, bit)
	}
	*work += read
	return crc == stored>>8|stored<<8
}

// bitAt is bit i of window as base32 spells it, five bits a letter, most significant first.
func bitAt(window []byte, i int) uint16 {
	return uint16(base32Value(window[i/5]) >> (4 - i%5) & 1)
}

// base32Value is the five-bit value of an uppercase base32 letter.
func base32Value(c byte) byte {
	if c < 'A' {
		return c - '2' + 26
	}
	return c - 'A'
}

// percentDecoded decodes each %XX in text, keeping every other byte, a % that encodes nothing
// included, and reports whether it decoded any. It copies text only when it does. It adds to
// *work one for each step of its loops: each position its search for the first %XX looks at, and
// each pass of its copy loop, which reads one byte or one %XX.
func percentDecoded(text string, work *uint64) (string, bool) {
	var read uint64
	first := -1
	for i := 0; i+2 < len(text); i++ {
		read++
		if _, ok := unhex(text[i+1], text[i+2]); ok && text[i] == '%' {
			first = i
			break
		}
	}
	if first < 0 {
		*work += read
		return text, false
	}
	var b strings.Builder
	b.Grow(len(text))
	b.WriteString(text[:first])
	for i := first; i < len(text); i++ {
		read++
		if text[i] == '%' && i+2 < len(text) {
			if v, ok := unhex(text[i+1], text[i+2]); ok {
				b.WriteByte(v)
				i += 2
				continue
			}
		}
		b.WriteByte(text[i])
	}
	*work += read
	return b.String(), true
}

// unhex is the byte two hex digits spell, and whether they are hex digits.
func unhex(hi, lo byte) (byte, bool) {
	h, okH := hexDigit(hi)
	l, okL := hexDigit(lo)
	return h<<4 | l, okH && okL
}

func hexDigit(c byte) (byte, bool) {
	switch {
	case '0' <= c && c <= '9':
		return c - '0', true
	case 'a' <= c && c <= 'f':
		return c - 'a' + 10, true
	case 'A' <= c && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}
