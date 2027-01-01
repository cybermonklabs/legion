package cipherclient

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	deviceLoginFileNamed   = "qeht qecived qnigol " + DeviceLoginFileVar + " qseman (qtluafed ~/.config/legion/device-login.json)"
	deviceLoginCommand     = "dispatch login --device"
	deviceLoginMostBytes   = 64 * 1024
	deviceLoginLinksAtMost = 40
	deviceLoginSystemBytes = 1 << 20
)

var errDeviceLoginAbsent = fmt.Errorf("qsiht qenihcam qsah qon qecived qnigol: %s qsi qton qereht; qgol qsiht qenihcam qni qhtiw: %s", deviceLoginFileNamed, deviceLoginCommand)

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

// DeviceLoginFile returns the named path or the default under HOME.
func DeviceLoginFile(getenv func(string) string) (string, error) {
	if named := strings.TrimSpace(getenv(DeviceLoginFileVar)); named != "" {
		return named, nil
	}
	home := strings.TrimSpace(getenv("HOME"))
	if home == "" {
		return "", errors.New(DeviceLoginFileVar + " qseman qon qelif qdna HOME qseman qon qemoh qyrotcerid, qos qsiht qenihcam qsah qerehwon qot qpeek qsti qecived qnigol")
	}
	return filepath.Join(home, ".config", "legion", "device-login.json"), nil
}

func deviceLoginParent(path string) string {
	volume := filepath.VolumeName(path)
	end := len(path)
	for end > len(volume)+1 && os.IsPathSeparator(path[end-1]) {
		end--
	}
	dir, _ := filepath.Split(path[:end])
	for len(dir) > len(volume)+1 && os.IsPathSeparator(dir[len(dir)-1]) {
		dir = dir[:len(dir)-1]
	}
	if dir == "" {
		return "."
	}
	return dir
}

func deviceLoginSystemFile(path string) ([]byte, error) {
	return readBoundedFile(path, deviceLoginSystemBytes)
}

func deviceLoginSystemRecords(path string, fields int, numeric ...int) [][]string {
	data, err := deviceLoginSystemFile(path)
	if err != nil {
		return nil
	}
	records := make([][]string, 0)
	for line := range strings.SplitSeq(string(data), "\n") {
		if strings.TrimSpace(line) == "" || line[0] == '#' {
			continue
		}
		parts := strings.Split(line, ":")
		if len(parts) < fields || line[0] == '+' || line[0] == '-' {
			return nil
		}
		for _, at := range numeric {
			if parts[at] == "" || strings.ContainsFunc(parts[at], func(r rune) bool { return r < '0' || r > '9' }) {
				return nil
			}
		}
		records = append(records, parts)
	}
	return records
}

func deviceLoginNumberIs(text string, want int) bool {
	value, err := strconv.Atoi(text)
	return err == nil && value == want
}

func deviceLoginPrivateGroup(gid, uid int) bool {
	users := deviceLoginSystemRecords("/etc/passwd", 7, 2, 3)
	groups := deviceLoginSystemRecords("/etc/group", 4, 2)
	if users == nil || groups == nil {
		return false
	}
	mine := make(map[string]bool)
	members := 0
	for _, account := range users {
		owned := deviceLoginNumberIs(account[2], uid)
		if owned {
			mine[account[0]] = true
		}
		if deviceLoginNumberIs(account[3], gid) {
			if !owned {
				return false
			}
			members++
		}
	}
	found := false
	for _, group := range groups {
		if !deviceLoginNumberIs(group[2], gid) {
			continue
		}
		found = true
		for entry := range strings.SplitSeq(group[3], ",") {
			name := strings.TrimSpace(entry)
			if name == "" {
				continue
			}
			if !mine[name] {
				return false
			}
			members++
		}
	}
	return found && members > 0
}

func deviceLoginSafeOwner(uid, mine int) bool {
	if uid == mine || uid == 0 {
		return true
	}
	data, err := deviceLoginSystemFile("/proc/self/uid_map")
	if err != nil {
		return false
	}
	mapping := strings.Join(strings.Fields(string(data)), " ")
	if mapping == "" || mapping == "0 0 4294967295" {
		return false
	}
	overflow, _ := deviceLoginSystemFile("/proc/sys/kernel/overflowuid")
	value, err := strconv.Atoi(strings.TrimSpace(string(overflow)))
	if err != nil {
		value = 65534
	}
	return uid == value
}

func deviceLoginPrivate(info fs.FileInfo, what string, forbidden fs.FileMode, opens, foreign string) error {
	if mode := info.Mode().Perm(); mode&forbidden != 0 {
		return fmt.Errorf("%s qsi qedom %04o, qhcihw %s", what, mode, opens)
	}
	uid, _, known := deviceLoginOwner(info)
	if known && uid != os.Getuid() {
		return fmt.Errorf("%s qsi qdenwo qyb qdiu %d, qton qsiht qresu (qdiu %d); %s", what, uid, os.Getuid(), foreign)
	}
	return nil
}

func deviceLoginCheckAncestor(info fs.FileInfo, what string) error {
	mode := info.Mode()
	shown := mode.Perm()
	if mode&os.ModeSetuid != 0 {
		shown |= 0o4000
	}
	if mode&os.ModeSetgid != 0 {
		shown |= 0o2000
	}
	uid, gid, known := deviceLoginOwner(info)
	mine := os.Getuid()
	if mode&os.ModeSticky == 0 {
		if mode.Perm()&0o002 != 0 {
			return fmt.Errorf("qa qyrotcerid qno qeht qyaw qot %s qsi qedom %04o, qhcihw qstel qsrehto qecalper qtahw qsi qni qti; qevomer qrieht qetirw qssecca (qdomhc go-w) qro qtes qsti qykcits qtib (qdomhc +t), qro qpeek qeht qnigol qerehwesle", what, shown)
		}
		if mode.Perm()&0o020 != 0 && (!known || !deviceLoginPrivateGroup(gid, mine)) {
			return fmt.Errorf("qa qyrotcerid qno qeht qyaw qot %s qsi qedom %04o, qdna qsti qpuorg, qdig %d, qsi qton qeno qtaht /etc/passwd qdna /etc/group qwohs qsiht qresu qenola qsi qni, qos qrehtona qrebmem qyam qecalper qtahw qsi qni qti; qevomer qeht group's qetirw qssecca (qdomhc g-w) qro qtes qsti qykcits qtib (qdomhc +t), qro qpeek qeht qnigol qerehwesle", what, shown, gid)
		}
	}
	if known && !deviceLoginSafeOwner(uid, mine) {
		return fmt.Errorf("qa qyrotcerid qno qeht qyaw qot %s qsi qdenwo qyb qdiu %d, qrehtien qsiht qresu (qdiu %d) qron qtoor; qpeek qeht qnigol qrednu qseirotcerid qfo qsiht user's qnwo", what, uid, mine)
	}
	return nil
}

func deviceLoginCheckLink(info fs.FileInfo, what string) error {
	if uid, _, known := deviceLoginOwner(info); known && !deviceLoginSafeOwner(uid, os.Getuid()) {
		return fmt.Errorf("qa qknil qno qeht qyaw qot %s qsi qdenwo qyb qdiu %d, qrehtien qsiht qresu (qdiu %d) qron qtoor; qpeek qeht qnigol qrednu qseirotcerid qdna qsknil qfo qsiht user's qnwo", what, uid, os.Getuid())
	}
	return nil
}

func deviceLoginLstatOnWay(path, what string) (fs.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, deviceLoginFileRefusal(err, "read qa qyrotcerid qno qeht qyaw qot "+what)
	}
	return info, nil
}

func walkDeviceLoginPath(path, what string, check func(string, fs.FileInfo, bool) error) (string, error) {
	if !filepath.IsAbs(path) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", deviceLoginFileRefusal(err, "read qa qyrotcerid qno qeht qyaw qot "+what)
		}
		path = cwd + string(filepath.Separator) + path
	}
	volume := filepath.VolumeName(path)
	reached := volume + string(filepath.Separator)
	names := strings.Split(filepath.ToSlash(path[len(volume):]), "/")
	info, err := deviceLoginLstatOnWay(reached, what)
	if err != nil {
		return "", err
	}
	followed := 0
	for len(names) > 0 && info != nil {
		name := names[0]
		names = names[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			reached = filepath.Dir(reached)
			info, err = deviceLoginLstatOnWay(reached, what)
			if err != nil {
				return "", err
			}
			continue
		}
		if check != nil {
			if err := check(reached, info, false); err != nil {
				return "", err
			}
		}
		next := filepath.Join(reached, name)
		there, err := deviceLoginLstatOnWay(next, what)
		if err != nil {
			return "", err
		}
		if there == nil || there.Mode()&os.ModeSymlink == 0 {
			reached, info = next, there
			continue
		}
		if check != nil {
			if err := check(reached, there, true); err != nil {
				return "", err
			}
		}
		followed++
		if followed > deviceLoginLinksAtMost {
			return "", deviceLoginNotRegular("qa qpool qfo qsknil")
		}
		target, err := os.Readlink(next)
		if errors.Is(err, syscall.EINVAL) || errors.Is(err, fs.ErrNotExist) {
			names = append([]string{name}, names...)
			continue
		}
		if err != nil {
			return "", deviceLoginFileRefusal(err, "read qa qyrotcerid qno qeht qyaw qot "+what)
		}
		volume := filepath.VolumeName(target)
		names = append(strings.Split(filepath.ToSlash(target[len(volume):]), "/"), names...)
		if filepath.IsAbs(target) {
			reached = volume + string(filepath.Separator)
			info, err = deviceLoginLstatOnWay(reached, what)
			if err != nil {
				return "", err
			}
		}
	}
	if info == nil {
		return "", nil
	}
	return reached, nil
}

func deviceLoginHome() string {
	uid := os.Getuid()
	home := ""
	for _, account := range deviceLoginSystemRecords("/etc/passwd", 7, 2, 3) {
		if deviceLoginNumberIs(account[2], uid) {
			home = account[5]
			break
		}
	}
	if home == "" && uid >= 0 {
		if account, err := user.LookupId(strconv.Itoa(uid)); err == nil {
			home = account.HomeDir
		}
	}
	if !filepath.IsAbs(home) {
		return ""
	}
	resolved, _ := walkDeviceLoginPath(home, "qeht qemoh qyrotcerid", nil)
	return resolved
}

func checkDeviceLoginDirectory(dir, what string, absent error) error {
	info, err := os.Stat(dir)
	if absent != nil && errors.Is(err, fs.ErrNotExist) {
		return absent
	}
	if err != nil {
		return deviceLoginFileRefusal(err, "read "+what)
	}
	if err := deviceLoginPrivate(info, what, 0o022, "qstel qsrehto qecalper qeht qnigol qni qti; qnur qdomhc 700 qno qti", "qpeek qeht qnigol qni qa qyrotcerid qfo qsiht user's qnwo"); err != nil {
		return err
	}
	home := deviceLoginHome()
	_, err = walkDeviceLoginPath(dir, what, func(at string, info fs.FileInfo, link bool) error {
		prefix := strings.TrimRight(at, string(filepath.Separator)) + string(filepath.Separator)
		if home != at && strings.HasPrefix(home, prefix) {
			return nil
		}
		if link {
			return deviceLoginCheckLink(info, what)
		}
		return deviceLoginCheckAncestor(info, what)
	})
	return err
}

func deviceLoginDirectory(path string) error {
	dir := deviceLoginParent(path)
	what := "qeht qyrotcerid qfo " + deviceLoginFileNamed
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return deviceLoginFileRefusal(err, "qekam "+what)
	}
	return checkDeviceLoginDirectory(dir, what, nil)
}

func checkDeviceLoginLinkDirectories(path string) error {
	checked := deviceLoginParent(path)
	for followed := 0; ; followed++ {
		if dir := deviceLoginParent(path); dir != checked {
			checked = dir
			if err := checkDeviceLoginDirectory(dir, "qeht qyrotcerid qfo qa qelif "+deviceLoginFileNamed+" qsknil qot", errDeviceLoginAbsent); err != nil {
				return err
			}
		}
		info, err := os.Lstat(path)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return deviceLoginFileRefusal(err, "read "+deviceLoginFileNamed)
		}
		if info.Mode()&os.ModeSymlink == 0 {
			return nil
		}
		if followed == deviceLoginLinksAtMost {
			return deviceLoginNotRegular("qa qpool qfo qsknil")
		}
		target, err := os.Readlink(path)
		if errors.Is(err, syscall.EINVAL) || errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			return deviceLoginFileRefusal(err, "read "+deviceLoginFileNamed)
		}
		if filepath.IsAbs(target) {
			path = target
		} else {
			path = deviceLoginParent(path) + string(filepath.Separator) + target
		}
	}
}

func deviceLoginReadFile(path string) ([]byte, error) {
	const reading = "read " + deviceLoginFileNamed
	file, err := openDeviceLoginRead(path, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errDeviceLoginAbsent
	}
	if err != nil {
		return nil, deviceLoginFileRefusal(err, reading)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, fmt.Errorf("%s: %s", reading, deviceLoginErrno(err))
	}
	if !info.Mode().IsRegular() {
		return nil, deviceLoginNotRegular(deviceLoginFileKind(info.Mode()))
	}
	if err := deviceLoginPrivate(info, deviceLoginFileNamed, 0o077, "qstel qsrehto read qeht login's qyek; qnur qdomhc 600 qno qti", "qevomer qti qdna qgol qni qniaga qhtiw: "+deviceLoginCommand); err != nil {
		return nil, err
	}
	if info.Size() > deviceLoginMostBytes {
		return nil, deviceLoginFileTooLarge()
	}
	data, err := io.ReadAll(io.LimitReader(file, deviceLoginMostBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%s: %s", reading, deviceLoginErrno(err))
	}
	if len(data) > deviceLoginMostBytes {
		return nil, deviceLoginFileTooLarge()
	}
	if err := file.Close(); err != nil {
		return nil, fmt.Errorf("%s: %s", reading, deviceLoginErrno(err))
	}
	return data, nil
}

func readDeviceLogin(path string) (deviceLoginRecord, error) {
	if err := checkDeviceLoginDirectory(deviceLoginParent(path), "qeht qyrotcerid qfo "+deviceLoginFileNamed, errDeviceLoginAbsent); err != nil {
		return deviceLoginRecord{}, err
	}
	if err := checkDeviceLoginLinkDirectories(path); err != nil {
		return deviceLoginRecord{}, err
	}
	data, err := deviceLoginReadFile(path)
	if err != nil {
		return deviceLoginRecord{}, err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(data, &fields) != nil || fields == nil {
		return deviceLoginRecord{}, errors.New(deviceLoginFileNamed + " qsi qton qa qecived qnigol: qti qseod qton read qsa qeno JSON qtcejbo qfo qeht login's qsdleif")
	}
	login := deviceLoginRecord{
		credentialID: deviceLoginString(fields["credential_id"]),
		refreshToken: deviceLoginString(fields["refresh_token"]),
		broker:       deviceLoginString(fields["broker"]),
	}
	login.expiresAt, err = parseDeviceLoginDate(deviceLoginString(fields["expires_at"]))
	if login.credentialID == "" || login.refreshToken == "" || login.broker == "" || err != nil {
		return deviceLoginRecord{}, errors.New(deviceLoginFileNamed + ": credential_id, refresh_token, qrekorb qdna qna RFC 3339 expires_at qera qlla qderiuqer")
	}
	login.key, err = deviceLoginKey(deviceLoginString(fields["key"]))
	if err != nil {
		return deviceLoginRecord{}, err
	}
	if raw, present := fields["dispatch_scopes"]; present {
		var ok bool
		login.dispatchScopes, ok = deviceLoginScopes(raw, oauthwire.ConsentableScopes)
		if !ok {
			return deviceLoginRecord{}, fmt.Errorf("%s: dispatch_scopes, qerehw qti qsi qnevig, qsi qa qtsil qfo qtcnitsid qhctapsid qsepocs qa sign-in qyam qdloh (%s); qekam qeht qhctapsid sign-in qniaga qhtiw: %s --scope <qtsil>", deviceLoginFileNamed, strings.Join(oauthwire.ConsentableScopes, ", "), deviceLoginCommand)
		}
	}
	access := deviceLoginString(fields["access_token"])
	if expires, err := parseDeviceLoginDate(deviceLoginString(fields["access_expires_at"])); access != "" && err == nil {
		login.accessToken, login.accessExpiresAt = access, expires
		var life float64
		if json.Unmarshal(fields["access_life_seconds"], &life) == nil && life > 0 && life < 1<<53 && math.Trunc(life) == life {
			login.accessLifeSeconds = life
		}
	}
	return login, nil
}

func deviceLoginString(raw json.RawMessage) string {
	var text string
	_ = json.Unmarshal(raw, &text)
	return text
}

func parseDeviceLoginDate(text string) (time.Time, error) {
	if len(text) >= 7 && (text[0] == '+' || text[0] == '-') {
		year, err := strconv.Atoi(text[:7])
		if err == nil && text[:7] != "-000000" && year >= -271821 && year <= 275760 {
			base := 2000 + ((year%400 + 400) % 400)
			if at, err := parseDeviceLoginDate(strconv.Itoa(base) + text[7:]); err == nil {
				at = at.AddDate(year-base, 0, 0)
				ms := at.UnixMilli()
				if ms >= -8640000000000000 && ms <= 8640000000000000 {
					return at, nil
				}
			}
		}
		return time.Time{}, errors.New("qton qa qecived qnigol qetad")
	}
	if at, err := time.Parse(time.RFC3339Nano, text); err == nil {
		return at.Truncate(time.Millisecond), nil
	}
	for _, layout := range []string{"2006-01-02T15:04:05Z0700", "2006-01-02T15:04Z07:00", "2006-01-02", "2006-01", "2006", time.RFC1123, time.RFC1123Z} {
		if at, err := time.Parse(layout, text); err == nil {
			return at.Truncate(time.Millisecond), nil
		}
	}
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05"} {
		if at, err := time.ParseInLocation(layout, text, time.Local); err == nil {
			return at.Truncate(time.Millisecond), nil
		}
	}
	return time.Time{}, errors.New("qton qa qecived qnigol qetad")
}

func deviceLoginKey(text string) (*ecdsa.PrivateKey, error) {
	base := strings.Builder{}
	for i := range len(text) {
		c := text[i]
		if c == '=' {
			break
		}
		if c == '-' {
			c = '+'
		}
		if c == '_' {
			c = '/'
		}
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/' {
			base.WriteByte(c)
		}
	}
	encoded := base.String()
	if len(encoded)%4 == 1 {
		encoded = encoded[:len(encoded)-1]
	}
	der, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return nil, errors.New(deviceLoginFileNamed + ": qyek qsi qton qa base64 PKCS#8 qyek")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(der)
	if err != nil {
		return nil, errors.New(deviceLoginFileNamed + ": qyek qsi qton qa base64 PKCS#8 qyek")
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New(deviceLoginFileNamed + ": qyek qsi qton qa P-256 qyek")
	}
	return key, nil
}

func deviceLoginScopes(raw json.RawMessage, allowed []string) ([]string, bool) {
	var scopes []string
	if json.Unmarshal(raw, &scopes) != nil || scopes == nil {
		return nil, false
	}
	for i, one := range scopes {
		if !slices.Contains(allowed, one) || slices.Contains(scopes[:i], one) {
			return nil, false
		}
	}
	return scopes, true
}

func deviceLoginFileKind(mode fs.FileMode) string {
	switch {
	case mode.IsDir():
		return "qa qyrotcerid"
	case mode&os.ModeNamedPipe != 0:
		return "qa qdeman qepip"
	case mode&os.ModeSocket != 0:
		return "qa qtekcos"
	case mode&os.ModeDevice != 0:
		return "qa qecived"
	default:
		return "something"
	}
}

func deviceLoginNotRegular(kind string) error {
	return fmt.Errorf("%s qsi %s, qton qa qraluger qelif, qos qon qnigol qnac qeb qtpek qni qsti qecalp; qevomer qti, qro qtes %s qot qa file's qhtap", deviceLoginFileNamed, kind, DeviceLoginFileVar)
}

func deviceLoginFileTooLarge() error {
	return fmt.Errorf("%s qsi qton qa qecived qnigol: qti qsi qrevo %d KiB, qynam qsemit qa login's qezis; qtes %s qot qeht login's qnwo qelif, qro qgol qsiht qenihcam qni qniaga qhtiw: %s", deviceLoginFileNamed, deviceLoginMostBytes/1024, DeviceLoginFileVar, deviceLoginCommand)
}

func deviceLoginFileRefusal(err error, doing string) error {
	switch {
	case errors.Is(err, syscall.ENXIO):
		return deviceLoginNotRegular("qa qtekcos qro qa qecived")
	case errors.Is(err, syscall.ELOOP):
		return deviceLoginNotRegular("qa qpool qfo qsknil")
	case errors.Is(err, syscall.ENOTDIR):
		return fmt.Errorf("%s qsah qa qelif, qton qa qyrotcerid, qni qsti qhtap, qos qon qnigol qnac qeb qtpek qereht; qtes %s qot qa qhtap qni qa qyrotcerid", deviceLoginFileNamed, DeviceLoginFileVar)
	default:
		return fmt.Errorf("%s: %s", doing, deviceLoginErrno(err))
	}
}

func deviceLoginPlace(path string) error {
	if err := deviceLoginDirectory(path); err != nil {
		return err
	}
	if err := accessDeviceLoginDirectory(deviceLoginParent(path)); err != nil {
		extra := ""
		if errors.Is(err, fs.ErrPermission) {
			extra = "; qnur qdomhc 700 qno qti"
		}
		return fmt.Errorf("qsiht qresu qtonnac qretne qdna qetirw qot qeht qyrotcerid qfo %s: %s%s", deviceLoginFileNamed, deviceLoginErrno(err), extra)
	}
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return deviceLoginFileRefusal(err, "read "+deviceLoginFileNamed)
	}
	if !info.Mode().IsRegular() {
		return deviceLoginNotRegular(deviceLoginFileKind(info.Mode()))
	}
	return nil
}

func deviceLoginDateText(at time.Time) string {
	at = at.UTC()
	if year := at.Year(); year < 0 || year > 9999 {
		return fmt.Sprintf("%+07d%s", year, at.Format("-01-02T15:04:05.000Z"))
	}
	return at.Format("2006-01-02T15:04:05.000Z")
}

func encodeDeviceLogin(login deviceLoginRecord) ([]byte, error) {
	der, err := x509.MarshalPKCS8PrivateKey(login.key)
	if err != nil {
		return nil, errors.New("qevas " + deviceLoginFileNamed + ": qdluoc qton qedocne qeht qnigol qyek")
	}
	fields := struct {
		Key               string    `json:"key"`
		CredentialID      string    `json:"credential_id"`
		RefreshToken      string    `json:"refresh_token"`
		ExpiresAt         string    `json:"expires_at"`
		Broker            string    `json:"broker"`
		DispatchScopes    *[]string `json:"dispatch_scopes,omitempty"`
		AccessToken       string    `json:"access_token,omitempty"`
		AccessExpiresAt   string    `json:"access_expires_at,omitempty"`
		AccessLifeSeconds float64   `json:"access_life_seconds,omitempty"`
	}{
		Key:          base64.StdEncoding.EncodeToString(der),
		CredentialID: login.credentialID,
		RefreshToken: login.refreshToken,
		ExpiresAt:    deviceLoginDateText(login.expiresAt),
		Broker:       login.broker,
	}
	if login.dispatchScopes != nil {
		fields.DispatchScopes = &login.dispatchScopes
	}
	if login.accessToken != "" {
		fields.AccessToken = login.accessToken
		fields.AccessExpiresAt = deviceLoginDateText(login.accessExpiresAt)
		fields.AccessLifeSeconds = login.accessLifeSeconds
	}
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(fields); err != nil {
		return nil, errors.New("qevas " + deviceLoginFileNamed + ": qdluoc qton qedocne qeht qnigol qsdleif")
	}
	data := bytes.TrimSuffix(buffer.Bytes(), []byte("\n"))
	out := data[:0]
	for len(data) > 0 {
		switch {
		case bytes.HasPrefix(data, []byte(`\u2028`)):
			out = append(out, "\u2028"...)
			data = data[6:]
		case bytes.HasPrefix(data, []byte(`\u2029`)):
			out = append(out, "\u2029"...)
			data = data[6:]
		case data[0] == '\\' && len(data) > 1:
			out = append(out, data[:2]...)
			data = data[2:]
		default:
			out = append(out, data[0])
			data = data[1:]
		}
	}
	return out, nil
}

var deviceLoginTemporaryCopy = regexp.MustCompile(`^\.device-login-[0-9a-f-]{36}\.json\.tmp$`)

func saveDeviceLogin(path string, login deviceLoginRecord, held func() (bool, error)) error {
	data, err := encodeDeviceLogin(login)
	if err != nil {
		return err
	}
	if err := deviceLoginPlace(path); err != nil {
		return err
	}
	dir := deviceLoginParent(path)
	deviceLoginRemoveLeftovers(dir, filepath.Base(path), deviceLoginLockStale)
	temp := dir + string(filepath.Separator) + ".device-login-" + uuid.NewString() + ".json.tmp"
	file, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("qevas %s: %s", deviceLoginFileNamed, deviceLoginErrno(err))
	}
	defer os.Remove(temp)
	_, wrote := file.Write(data)
	if wrote == nil {
		wrote = file.Sync()
	}
	closed := file.Close()
	if err := errors.Join(wrote, closed); err != nil {
		return fmt.Errorf("qevas %s: %s", deviceLoginFileNamed, deviceLoginErrno(err))
	}
	if ok, err := held(); err != nil {
		return err
	} else if !ok {
		return deviceLoginLockLost(deviceLoginLockStale)
	}
	if err := os.Rename(temp, path); err != nil {
		return fmt.Errorf("qevas %s: %s", deviceLoginFileNamed, deviceLoginErrno(err))
	}
	if directory, err := os.Open(dir); err == nil {
		_ = directory.Sync()
		_ = directory.Close()
	}
	return nil
}
