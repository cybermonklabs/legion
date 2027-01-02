package dispatchsettings

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"io"
	"math"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/agenthost/hookkit"
)

const (
	deviceLoginFileNamed = "the device login " + deviceLoginFileVar + " names (default ~/.config/legion/device-login.json)"
	loginLinksAtMost     = 40
	loginRead            = unix.O_RDONLY | unix.O_NONBLOCK | unix.O_NOCTTY
	stickyBit            = 0o1000
	initialUIDMap        = "0 0 4294967295"
	defaultOverflowUID   = 65534
)

var dispatchSignInScopes = []string{"person", "p0", "issue-create"}

type deviceLogin struct {
	key               *ecdsa.PrivateKey
	credentialID      string
	refreshToken      string
	expiresAt         time.Time
	broker            string
	accessToken       string
	accessExpiresAt   *time.Time
	accessLifeSeconds *float64
	dispatchScopes    []string
}

type fileStat struct {
	mode     uint32
	uid, gid uint32
	size     int64
}

func (s fileStat) kind() uint32 { return s.mode & unix.S_IFMT }

func (s fileStat) isSymbolicLink() bool { return s.kind() == unix.S_IFLNK }

func statOf(stat *unix.Stat_t) fileStat {
	return fileStat{mode: stat.Mode, uid: stat.Uid, gid: stat.Gid, size: stat.Size}
}

func statPath(path string) (fileStat, error) {
	var stat unix.Stat_t
	if err := unix.Stat(path, &stat); err != nil {
		return fileStat{}, err
	}
	return statOf(&stat), nil
}

func lstatPath(path string) (fileStat, error) {
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		return fileStat{}, err
	}
	return statOf(&stat), nil
}

func octalMode(mode uint32) string {
	text := strconv.FormatUint(uint64(mode), 8)
	for len(text) < 4 {
		text = "0" + text
	}
	return text
}

func nodeDirname(path string) string {
	if path == "" {
		return "."
	}
	rooted := path[0] == '/'
	end := -1
	matchedSlash := true
	for i := len(path) - 1; i >= 1; i-- {
		if path[i] == '/' {
			if !matchedSlash {
				end = i
				break
			}
		} else {
			matchedSlash = false
		}
	}
	if end == -1 {
		if rooted {
			return "/"
		}
		return "."
	}
	if rooted && end == 1 {
		return "//"
	}
	return path[:end]
}

func checkPrivate(info fileStat, what string, forbidden uint32, opens, notOwned string) error {
	mode := info.mode & 0o777
	if mode&forbidden != 0 {
		return newSettingError(what + " is mode " + octalMode(mode) + ", which " + opens)
	}
	if uid := uint32(os.Getuid()); info.uid != uid {
		return newSettingError(what + " is owned by uid " + strconv.FormatUint(uint64(info.uid), 10) + ", not this user (uid " + strconv.FormatUint(uint64(uid), 10) + "); " + notOwned)
	}
	return nil
}

func systemFile(path string) (string, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	return decodeUTF8(raw), true
}

func jsParseInt(text string) (int64, bool) {
	text = hookkit.TrimJS(text)
	sign := int64(1)
	if text != "" && (text[0] == '+' || text[0] == '-') {
		if text[0] == '-' {
			sign = -1
		}
		text = text[1:]
	}
	end := 0
	for end < len(text) && text[end] >= '0' && text[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0, false
	}
	value, err := strconv.ParseInt(text[:end], 10, 64)
	if err != nil {
		return 0, false
	}
	return sign * value, true
}

func safeOwner(uid, mine uint32) bool {
	if uid == mine || uid == 0 {
		return true
	}
	text, _ := systemFile("/proc/self/uid_map")
	var lines []string
	for line := range strings.SplitSeq(hookkit.TrimJS(text), "\n") {
		lines = append(lines, strings.Join(hookkit.SplitJSSpace(hookkit.TrimJS(line)), " "))
	}
	if lines[0] == "" || (len(lines) == 1 && lines[0] == initialUIDMap) {
		return false
	}
	overflow, _ := systemFile("/proc/sys/kernel/overflowuid")
	named, ok := jsParseInt(overflow)
	if !ok {
		named = defaultOverflowUID
	}
	return int64(uid) == named
}

var (
	signedRecord = regexp.MustCompile(`^[+-]`)
	digitsOnly   = regexp.MustCompile(`^\d+$`)
)

func systemRecords(path string, fields int, numbers ...int) ([][]string, bool) {
	text, ok := systemFile(path)
	if !ok {
		return nil, false
	}
	var read [][]string
	for line := range strings.SplitSeq(text, "\n") {
		if hookkit.TrimJS(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		record := strings.Split(line, ":")
		if len(record) < fields || signedRecord.MatchString(line) {
			return nil, false
		}
		for _, at := range numbers {
			if !digitsOnly.MatchString(record[at]) {
				return nil, false
			}
		}
		read = append(read, record)
	}
	return read, true
}

func recordNumber(text string) float64 {
	value, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return math.Inf(1)
	}
	return value
}

func privateGroup(gid, mine uint32) bool {
	users, ok := systemRecords("/etc/passwd", 7, 2, 3)
	if !ok {
		return false
	}
	groups, ok := systemRecords("/etc/group", 4, 2)
	if !ok {
		return false
	}
	var named [][]string
	for _, group := range groups {
		if recordNumber(group[2]) == float64(gid) {
			named = append(named, group)
		}
	}
	if len(named) == 0 {
		return false
	}
	myNames := map[string]bool{}
	for _, account := range users {
		if recordNumber(account[2]) == float64(mine) {
			myNames[account[0]] = true
		}
	}
	members := 0
	for _, account := range users {
		if recordNumber(account[3]) != float64(gid) {
			continue
		}
		if recordNumber(account[2]) != float64(mine) {
			return false
		}
		members++
	}
	for _, group := range named {
		for name := range strings.SplitSeq(group[3], ",") {
			name = hookkit.TrimJS(name)
			if name == "" {
				continue
			}
			if !myNames[name] {
				return false
			}
			members++
		}
	}
	return members > 0
}

func uidText(uid uint32) string { return strconv.FormatUint(uint64(uid), 10) }

func checkOnTheWay(info fileStat, what string) error {
	onTheWay := "a directory on the way to " + what
	mode := info.mode & 0o7777
	shown := octalMode(mode)
	mine := uint32(os.Getuid())
	if mode&stickyBit == 0 && mode&0o002 != 0 {
		return newSettingError(onTheWay + " is mode " + shown + ", which lets others replace what is in it; remove their write access (chmod go-w) or set its sticky bit (chmod +t), or keep the login elsewhere")
	}
	if mode&stickyBit == 0 && mode&0o020 != 0 && !privateGroup(info.gid, mine) {
		return newSettingError(onTheWay + " is mode " + shown + ", and its group, gid " + uidText(info.gid) + ", is not one that /etc/passwd and /etc/group show this user alone is in, so another member may replace what is in it; remove the group's write access (chmod g-w) or set its sticky bit (chmod +t), or keep the login elsewhere")
	}
	if !safeOwner(info.uid, mine) {
		return newSettingError(onTheWay + " is owned by uid " + uidText(info.uid) + ", neither this user (uid " + uidText(mine) + ") nor root; keep the login under directories of this user's own")
	}
	return nil
}

func checkLinkOnTheWay(info fileStat, what string) error {
	mine := uint32(os.Getuid())
	if !safeOwner(info.uid, mine) {
		return newSettingError("a link on the way to " + what + " is owned by uid " + uidText(info.uid) + ", neither this user (uid " + uidText(mine) + ") nor root; keep the login under directories and links of this user's own")
	}
	return nil
}

func lstatOnTheWay(path, what string) (*fileStat, error) {
	info, err := lstatPath(path)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, nil
		}
		return nil, loginRefusedBy(err, "read a directory on the way to "+what)
	}
	return &info, nil
}

type onTheWay struct {
	directory func(reached string, info fileStat) error
	link      func(inside string, info fileStat) error
}

func walkTheWay(path, what string, meet *onTheWay) (string, bool, error) {
	if !filepath.IsAbs(path) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", false, loginRefusedBy(err, "read a directory on the way to "+what)
		}
		path = cwd + "/" + path
	}
	names := strings.Split(path, "/")
	reached := "/"
	info, err := lstatOnTheWay(reached, what)
	if err != nil {
		return "", false, err
	}
	followed := 0
	for len(names) > 0 {
		name := names[0]
		names = names[1:]
		if info == nil {
			return "", false, nil
		}
		if name == "" || name == "." {
			continue
		}
		if name == ".." {
			reached = nodeDirname(reached)
			if info, err = lstatOnTheWay(reached, what); err != nil {
				return "", false, err
			}
			continue
		}
		if meet != nil {
			if err := meet.directory(reached, *info); err != nil {
				return "", false, err
			}
		}
		next := reached + "/" + name
		if reached == "/" {
			next = "/" + name
		}
		here, err := lstatOnTheWay(next, what)
		if err != nil {
			return "", false, err
		}
		if here == nil || !here.isSymbolicLink() {
			reached, info = next, here
			continue
		}
		if meet != nil {
			if err := meet.link(reached, *here); err != nil {
				return "", false, err
			}
		}
		followed++
		if followed > loginLinksAtMost {
			return "", false, notARegularFile("a loop of links")
		}
		target, err := os.Readlink(next)
		if err != nil {
			if !errors.Is(err, unix.EINVAL) && !errors.Is(err, unix.ENOENT) {
				return "", false, loginRefusedBy(err, "read a directory on the way to "+what)
			}
			names = append([]string{name}, names...)
			continue
		}
		names = append(strings.Split(target, "/"), names...)
		if filepath.IsAbs(target) {
			reached = "/"
			if info, err = lstatOnTheWay(reached, what); err != nil {
				return "", false, err
			}
		}
	}
	if info == nil {
		return "", false, nil
	}
	return reached, true, nil
}

func homeReached() (string, bool) {
	mine := float64(os.Getuid())
	home, found := "", false
	if users, ok := systemRecords("/etc/passwd", 7, 2, 3); ok {
		for _, account := range users {
			if recordNumber(account[2]) == mine {
				home, found = account[5], true
				break
			}
		}
	}
	if !found {
		account, err := user.LookupId(strconv.Itoa(os.Getuid()))
		if err != nil {
			return "", false
		}
		home = account.HomeDir
	}
	if !filepath.IsAbs(home) {
		return "", false
	}
	reached, ok, err := walkTheWay(home, "the home directory", nil)
	if err != nil || !ok {
		return "", false
	}
	return reached, true
}

func checkDirectoriesOnTheWay(dir, what string) error {
	home, known := homeReached()
	aboveHome := func(at string) bool {
		return known && home != at && (at == "/" || strings.HasPrefix(home, at+"/"))
	}
	_, _, err := walkTheWay(dir, what, &onTheWay{
		directory: func(at string, info fileStat) error {
			if aboveHome(at) {
				return nil
			}
			return checkOnTheWay(info, what)
		},
		link: func(inside string, info fileStat) error {
			if aboveHome(inside) {
				return nil
			}
			return checkLinkOnTheWay(info, what)
		},
	})
	return err
}

func checkLoginDirectory(dir string, absent func() error, what string) error {
	info, err := statPath(dir)
	if err != nil {
		if absent != nil && errors.Is(err, unix.ENOENT) {
			return absent()
		}
		return loginRefusedBy(err, "read "+what)
	}
	if err := checkPrivate(info, what, 0o022, "lets others replace the login in it; run chmod 700 on it", "keep the login in a directory of this user's own"); err != nil {
		return err
	}
	return checkDirectoriesOnTheWay(dir, what)
}

const loginDirectoryNamed = "the directory of " + deviceLoginFileNamed

func fileKind(info fileStat) string {
	switch info.kind() {
	case unix.S_IFDIR:
		return "a directory"
	case unix.S_IFIFO:
		return "a named pipe"
	case unix.S_IFSOCK:
		return "a socket"
	case unix.S_IFCHR, unix.S_IFBLK:
		return "a device"
	}
	return "something"
}

func notARegularFile(what string) error {
	return newSettingError(deviceLoginFileNamed + " is " + what + ", not a regular file, so no login can be kept in its place; remove it, or set " + deviceLoginFileVar + " to a file's path")
}

func loginRefusedBy(err error, doing string) error {
	switch code := readErrorCode(err); code {
	case "ENXIO":
		return notARegularFile("a socket or a device")
	case "ELOOP":
		return notARegularFile("a loop of links")
	case "ENOTDIR":
		return newSettingError(deviceLoginFileNamed + " has a file, not a directory, in its path, so no login can be kept there; set " + deviceLoginFileVar + " to a path in a directory")
	default:
		return newSettingError(doing + ": " + code)
	}
}

func deviceLoginDirectory(path string) error {
	dir := nodeDirname(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return loginRefusedBy(err, "make "+loginDirectoryNamed)
	}
	return checkLoginDirectory(dir, nil, loginDirectoryNamed)
}

func deviceLoginPlace(path string) error {
	if err := deviceLoginDirectory(path); err != nil {
		return err
	}
	if err := unix.Access(nodeDirname(path), unix.W_OK|unix.X_OK); err != nil {
		code := readErrorCode(err)
		cure := ""
		if code == "EACCES" {
			cure = "; run chmod 700 on it"
		}
		return newSettingError("this user cannot enter and write to " + loginDirectoryNamed + ": " + code + cure)
	}
	info, err := statPath(path)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil
		}
		return loginRefusedBy(err, "read "+deviceLoginFileNamed)
	}
	if info.kind() != unix.S_IFREG {
		return notARegularFile(fileKind(info))
	}
	return nil
}

func checkLinkDirectories(path string, absent func() error) error {
	checked := nodeDirname(path)
	at := path
	for followed := 0; ; followed++ {
		if dir := nodeDirname(at); dir != checked {
			checked = dir
			if err := checkLoginDirectory(checked, absent, "the directory of a file "+deviceLoginFileNamed+" links to"); err != nil {
				return err
			}
		}
		info, err := lstatPath(at)
		if err != nil {
			if errors.Is(err, unix.ENOENT) {
				return nil
			}
			return loginRefusedBy(err, "read "+deviceLoginFileNamed)
		}
		if !info.isSymbolicLink() {
			return nil
		}
		if followed == loginLinksAtMost {
			return notARegularFile("a loop of links")
		}
		target, err := os.Readlink(at)
		if err != nil {
			if errors.Is(err, unix.EINVAL) || errors.Is(err, unix.ENOENT) {
				return nil
			}
			return loginRefusedBy(err, "read "+deviceLoginFileNamed)
		}
		if filepath.IsAbs(target) {
			at = target
		} else {
			at = nodeDirname(at) + "/" + target
		}
	}
}

func readLoginBytes(path string, absent func() error) ([]byte, error) {
	failed := func(err error) error {
		return newSettingError("read " + deviceLoginFileNamed + ": " + readErrorCode(err))
	}
	fd, err := unix.Open(path, loginRead|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ENOENT) {
			return nil, absent()
		}
		return nil, loginRefusedBy(err, "read "+deviceLoginFileNamed)
	}
	file := os.NewFile(uintptr(fd), path)
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		_ = file.Close()
		return nil, failed(err)
	}
	info := statOf(&stat)
	checked := func() error {
		if info.kind() != unix.S_IFREG {
			return notARegularFile(fileKind(info))
		}
		if err := checkPrivate(info, deviceLoginFileNamed, 0o077, "lets others read the login's key; run chmod 600 on it", "remove it and log in again with: "+deviceLoginCommand); err != nil {
			return err
		}
		if info.size > deviceLoginMostBytes {
			return newSettingError(deviceLoginFileNamed + " is not a device login: it is over " + strconv.Itoa(deviceLoginMostBytes/1024) + " KiB, many times a login's size; set " + deviceLoginFileVar + " to the login's own file, or log this machine in again with: " + deviceLoginCommand)
		}
		return nil
	}
	if err := checked(); err != nil {
		_ = file.Close()
		return nil, err
	}
	data, err := io.ReadAll(file)
	if err != nil {
		_ = file.Close()
		return nil, failed(err)
	}
	if err := file.Close(); err != nil {
		return nil, failed(err)
	}
	return data, nil
}

func loginMember(json hookkit.Object, name string) string {
	value, _ := json.Get(name)
	text, _ := value.(string)
	return text
}

func wholeMember(json hookkit.Object, name string) *float64 {
	value, _ := json.Get(name)
	number, ok := value.(float64)
	if !ok || number != math.Trunc(number) || math.Abs(number) > 1<<53-1 || !(number > 0) {
		return nil
	}
	return &number
}

func distinctScopes(value any, allowed []string) ([]string, bool) {
	list, ok := value.([]any)
	if !ok {
		return nil, false
	}
	scopes := make([]string, 0, len(list))
	for _, item := range list {
		scope, ok := item.(string)
		if !ok || !slices.Contains(allowed, scope) || slices.Contains(scopes, scope) {
			return nil, false
		}
		scopes = append(scopes, scope)
	}
	return scopes, true
}

func scopesMember(json hookkit.Object, name string) ([]string, error) {
	value, present := json.Get(name)
	if !present {
		return nil, nil
	}
	scopes, ok := distinctScopes(value, dispatchSignInScopes)
	if !ok {
		return nil, newSettingError(deviceLoginFileNamed + ": " + name + ", where it is given, is a list of distinct Dispatch scopes a sign-in may hold (" + strings.Join(dispatchSignInScopes, ", ") + "); make the Dispatch sign-in again with: " + deviceLoginCommand + " --scope <list>")
	}
	return scopes, nil
}

func nodeBase64(text string) []byte {
	var clean strings.Builder
	for i := range len(text) {
		c := text[i]
		if c == '=' {
			break
		}
		switch {
		case c == '-':
			c = '+'
		case c == '_':
			c = '/'
		}
		if c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/' {
			clean.WriteByte(c)
		}
	}
	encoded := clean.String()
	if len(encoded)%4 == 1 {
		encoded = encoded[:len(encoded)-1]
	}
	der, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		return nil
	}
	return der
}

func loginKeyOf(text string) (*ecdsa.PrivateKey, error) {
	parsed, err := x509.ParsePKCS8PrivateKey(nodeBase64(text))
	if err != nil {
		return nil, newSettingError(deviceLoginFileNamed + ": key is not a base64 PKCS#8 key")
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, newSettingError(deviceLoginFileNamed + ": key is not a P-256 key")
	}
	return key, nil
}

func noDeviceLogin() error {
	return newSettingError("this machine has no device login: " + deviceLoginFileNamed + " is not there; log this machine in with: " + deviceLoginCommand)
}

func readDeviceLogin(path string, held *hookkit.Held) (*deviceLogin, error) {
	if err := checkLoginDirectory(nodeDirname(path), noDeviceLogin, loginDirectoryNamed); err != nil {
		return nil, err
	}
	if err := checkLinkDirectories(path, noDeviceLogin); err != nil {
		return nil, err
	}
	data, err := readLoginBytes(path, noDeviceLogin)
	if err != nil {
		return nil, err
	}
	parsed, err := hookkit.DecodeJS([]byte(decodeUTF8(data)))
	json, isObject := parsed.(hookkit.Object)
	if err != nil || !isObject {
		return nil, newSettingError(deviceLoginFileNamed + " is not a device login: it does not read as one JSON object of the login's fields")
	}
	credentialID := loginMember(json, "credential_id")
	refreshToken := loginMember(json, "refresh_token")
	broker := loginMember(json, "broker")
	expiresAt, dated := jsDateOf(loginMember(json, "expires_at"))
	if credentialID == "" || refreshToken == "" || broker == "" || !dated {
		return nil, newSettingError(deviceLoginFileNamed + ": credential_id, refresh_token, broker and an RFC 3339 expires_at are all required")
	}
	key, err := loginKeyOf(loginMember(json, "key"))
	if err != nil {
		return nil, err
	}
	scopes, err := scopesMember(json, "dispatch_scopes")
	if err != nil {
		return nil, err
	}
	login := &deviceLogin{
		key:            key,
		credentialID:   credentialID,
		refreshToken:   holding(held, refreshToken),
		expiresAt:      expiresAt,
		broker:         broker,
		dispatchScopes: scopes,
	}
	accessToken := loginMember(json, "access_token")
	accessText := loginMember(json, "access_expires_at")
	if accessToken != "" && accessText != "" {
		if accessExpiresAt, ok := jsDateOf(accessText); ok {
			login.accessToken = holding(held, accessToken)
			login.accessExpiresAt = &accessExpiresAt
			login.accessLifeSeconds = wholeMember(json, "access_life_seconds")
		}
	}
	return login, nil
}

func loginJSON(login *deviceLogin) (string, error) {
	der, err := x509.MarshalPKCS8PrivateKey(login.key)
	if err != nil {
		return "", err
	}
	object := hookkit.Object{
		{Key: "key", Value: base64.StdEncoding.EncodeToString(der)},
		{Key: "credential_id", Value: login.credentialID},
		{Key: "refresh_token", Value: login.refreshToken},
		{Key: "expires_at", Value: isoString(login.expiresAt)},
		{Key: "broker", Value: login.broker},
	}
	if login.dispatchScopes != nil {
		object = append(object, hookkit.Field{Key: "dispatch_scopes", Value: login.dispatchScopes})
	}
	if login.accessToken != "" && login.accessExpiresAt != nil {
		object = append(object,
			hookkit.Field{Key: "access_token", Value: login.accessToken},
			hookkit.Field{Key: "access_expires_at", Value: isoString(*login.accessExpiresAt)})
		if login.accessLifeSeconds != nil {
			object = append(object, hookkit.Field{Key: "access_life_seconds", Value: *login.accessLifeSeconds})
		}
	}
	return hookkit.StringifyValue(object), nil
}

func saveDeviceLogin(path string, login *deviceLogin, held func() (bool, error)) error {
	dir := nodeDirname(path)
	data, err := loginJSON(login)
	if err != nil {
		return err
	}
	if err := deviceLoginPlace(path); err != nil {
		return err
	}
	removeUntouched(dir, temporaryLoginCopy.MatchString)
	removeLeftLocks(path)
	temp := filepath.Join(dir, ".device-login-"+hookkit.RandomUUID()+".json.tmp")
	saveFailed := func(err error) error {
		return errors.New("save " + deviceLoginFileNamed + ": " + readErrorCode(err))
	}
	defer func() { _ = unix.Unlink(temp) }()
	file, err := os.OpenFile(temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return saveFailed(err)
	}
	_, wrote := file.WriteString(data)
	if wrote == nil {
		wrote = file.Sync()
	}
	if closed := file.Close(); wrote == nil {
		wrote = closed
	}
	if wrote != nil {
		return saveFailed(wrote)
	}
	if owned, err := held(); err != nil {
		return err
	} else if !owned {
		return deviceLoginLockLost(lockLostThen)
	}
	if err := os.Rename(temp, path); err != nil {
		return saveFailed(err)
	}
	if directory, err := os.Open(dir); err == nil {
		_ = directory.Sync()
		_ = directory.Close()
	}
	return nil
}

func isoString(at time.Time) string {
	at = at.UTC()
	if year := at.Year(); year < 0 || year > 9999 {
		sign := "+"
		if year < 0 {
			sign, year = "-", -year
		}
		digits := strconv.Itoa(year)
		for len(digits) < 6 {
			digits = "0" + digits
		}
		return sign + digits + at.Format("-01-02T15:04:05.000Z")
	}
	return at.Format("2006-01-02T15:04:05.000Z")
}

func jsDateOf(text string) (time.Time, bool) {
	at, ok := parseJSDateText(text)
	if !ok {
		return time.Time{}, false
	}
	ms := at.UnixMilli()
	if ms < -8_640_000_000_000_000 || ms > 8_640_000_000_000_000 {
		return time.Time{}, false
	}
	return time.UnixMilli(ms).UTC(), true
}

func parseJSDateText(text string) (time.Time, bool) {
	if len(text) >= 7 && (text[0] == '+' || text[0] == '-') {
		year, err := strconv.Atoi(text[:7])
		if err != nil || text[:7] == "-000000" || year < -271821 || year > 275760 {
			return time.Time{}, false
		}
		base := 2000 + ((year%400 + 400) % 400)
		at, ok := parseJSDateText(strconv.Itoa(base) + text[7:])
		if !ok {
			return time.Time{}, false
		}
		return at.AddDate(year-base, 0, 0), true
	}
	if at, err := time.Parse(time.RFC3339Nano, text); err == nil {
		return at, true
	}
	for _, layout := range []string{"2006-01-02T15:04:05Z0700", "2006-01-02T15:04Z07:00", "2006-01-02", "2006-01", "2006", time.RFC1123, time.RFC1123Z} {
		if at, err := time.Parse(layout, text); err == nil {
			return at, true
		}
	}
	for _, layout := range []string{"2006-01-02T15:04:05", "2006-01-02T15:04", "2006-01-02 15:04:05"} {
		if at, err := time.ParseInLocation(layout, text, time.Local); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}
