package bus

import (
	"context"
	"fmt"
	"net/url"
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
// is minted for. NkeySeedEnvVar and the two service variables are exported for what writes a
// process's environment.
const (
	nkeySeedFileVariable        = "NATS_NKEY_SEED_FILE"
	NkeySeedEnvVar              = "NATS_NKEY_SEED"
	ServiceTokenFileEnvVar      = "NATS_SERVICE_TOKEN_FILE"
	ServiceGoogleAudienceEnvVar = "NATS_SERVICE_GOOGLE_AUDIENCE"
)

// serviceVariables are the variables a process names a service's platform token with, the ones
// credential presents one from and ServiceCredentialSources names.
var serviceVariables = []string{ServiceTokenFileEnvVar, ServiceGoogleAudienceEnvVar}

// credential is the NATS credential this process connects as, from its environment, as the option
// every connection of a bus client applies; nil is no credential. A service token
// (ServiceTokenFileEnvVar, ServiceGoogleAudienceEnvVar) is presented through natscred.Service, and
// its keeper runs beside each connection (keepAlongside); a seed is presented as an nkey user
// (nkeyCredential). A process connects as one identity, so a service variable set beside any
// other credential variable is an error naming both, never a choice between them; the two seed
// variables keep the rule they always had, the file winning. Neither set is no credential, as
// every connection was before servers required one. No error carries a seed or a token.
func credential(lookup func(string) (string, bool)) (nats.Option, error) {
	set := func(names ...string) []string {
		var named []string
		for _, name := range names {
			if _, ok := lookup(name); ok {
				named = append(named, name)
			}
		}
		return named
	}
	services, seeds := set(serviceVariables...), set(nkeySeedFileVariable, NkeySeedEnvVar)
	switch {
	case len(services) == 2:
		return nil, fmt.Errorf("%s and %s are both set; a process connects to NATS as one identity, so set one", services[0], services[1])
	case len(services) == 1 && len(seeds) > 0:
		return nil, fmt.Errorf("%s and %s are both set; a process connects to NATS as one identity, so set one", services[0], seeds[0])
	}
	if file, ok := lookup(ServiceTokenFileEnvVar); ok {
		if file == "" {
			return nil, fmt.Errorf("%s is set but empty", ServiceTokenFileEnvVar)
		}
		reader := natscred.ServiceFile(file, ServiceTokenFileEnvVar)
		if _, err := reader.Read(); err != nil {
			return nil, err
		}
		return keptService(reader), nil
	}
	if audience, ok := lookup(ServiceGoogleAudienceEnvVar); ok {
		if strings.TrimSpace(audience) == "" {
			return nil, fmt.Errorf("%s is set but empty", ServiceGoogleAudienceEnvVar)
		}
		return keptService(natscred.ServiceGoogle(strings.TrimSpace(audience), ServiceGoogleAudienceEnvVar)), nil
	}
	return nkeyCredential(lookup)
}

// ServiceCredentialSources names what in a connection's settings would present a service's
// credential, which the auth service (internal/cipher/natscallout) answers with the grant of the
// account the token names: variables, each of the service variables lookup finds set (the list
// credential presents a token from), and positions, the 1-based position in urls of each URL whose
// user info names a service's user (natscred.IsServiceUser) with a password that is not empty.
// nats.go sends such a URL's user and password in its CONNECT in place of every credential the
// options give (connectProto, nats.go v1.55.0 nats.go:3133-3158), and the auth service reads them as
// a service's user and its token. Each URL is read as nats.go reads one, trimmed and with nats://
// added where it names no scheme; one that does not parse names no user, and Connect and Dial
// refuse it before any dial (checkedNATSURLs). It answers names and positions alone, never a value,
// a user, a password or any other part of a URL, so a caller refuses naming these.
func ServiceCredentialSources(lookup func(string) (string, bool), urls []string) (variables []string, positions []int) {
	for _, name := range serviceVariables {
		if _, set := lookup(name); set {
			variables = append(variables, name)
		}
	}
	for index, raw := range urls {
		server := strings.TrimSpace(raw)
		if !strings.Contains(server, "://") {
			server = "nats://" + server
		}
		parsed, err := url.Parse(server)
		if err != nil || parsed.User == nil {
			continue
		}
		if password, ok := parsed.User.Password(); ok && password != "" && natscred.IsServiceUser(parsed.User.Username()) {
			positions = append(positions, index+1)
		}
	}
	return variables, positions
}

// ConnectsAsStaticUser reports whether a process whose environment lookup reads connects to NATS as
// an nkey user (NATS_NKEY_SEED_FILE or NATS_NKEY_SEED) and with no service token: a user whose grant
// is the hub's own configuration, not the auth service's answer (internal/cipher/natscallout). Such
// a grant holds no call the auth service alone grants, PrivateProjectsBucket's among them, so a
// caller that would make one asks nothing: the server would refuse it.
func ConnectsAsStaticUser(lookup func(string) (string, bool)) bool {
	set := func(name string) bool { _, ok := lookup(name); return ok }
	return (set(nkeySeedFileVariable) || set(NkeySeedEnvVar)) && !set(ServiceTokenFileEnvVar) && !set(ServiceGoogleAudienceEnvVar)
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

// nkeyCredential is the nkey user credential names when no service token is set: the trimmed
// contents of the file NATS_NKEY_SEED_FILE names, else NATS_NKEY_SEED. A set variable is
// authoritative, and the file pointer wins over the seed: an empty pointer, or a missing,
// unreadable or blank file, is an error naming the variable, never a fallback to NATS_NKEY_SEED or
// to no credential (Legion's X_FILE rule, the Legion daemon's config.ReadSecretPointer); so is a
// blank NATS_NKEY_SEED, and a seed that is not a user nkey seed. A file that could not be read is
// named by the variable and the system's reason alone (redact.File), never by its path or the
// error's own text, which repeats it: the path is where a person who pasted the seed itself put
// it. A file that was read is named by its path too. Neither set is a nil option. No error carries
// the seed.
// Deploy order: a process gets a seed only after its server has nkey users (the SRE's stage 1, with
// the no_auth_user fallback); a server with no users sends no nonce, and nats.go then refuses the
// nkey ("nats: nkeys not supported by the server") rather than connecting without it.
func nkeyCredential(lookup func(string) (string, bool)) (nats.Option, error) {
	var seed, source string
	if file, set := lookup(nkeySeedFileVariable); set {
		if file == "" {
			return nil, fmt.Errorf("%s is set but empty", nkeySeedFileVariable)
		}
		contents, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("%s names a file that could not be read: %w", nkeySeedFileVariable, redact.File(err))
		}
		seed = strings.TrimSpace(string(contents))
		if seed == "" {
			return nil, fmt.Errorf("%s names %s, which is empty", nkeySeedFileVariable, file)
		}
		source = fmt.Sprintf("%s (%s)", nkeySeedFileVariable, file)
	} else if value, set := lookup(NkeySeedEnvVar); set {
		seed = strings.TrimSpace(value)
		if seed == "" {
			return nil, fmt.Errorf("%s is set but empty", NkeySeedEnvVar)
		}
		source = NkeySeedEnvVar
	} else {
		return nil, nil
	}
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
