package main

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/fileowner"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/procgroup"
)

const (
	slotAWSAccessKeyID     = "aws-access-key-id"
	slotAWSSecretAccessKey = "aws-" + "secret-access-key"
	slotAWSSessionToken    = "aws-session-token"
)

var airlockFixedNoProxy = []string{
	"localhost",
	"127.0.0.1",
	"::1",
	".svc",
	".cluster.local",
	".internal",
	".ts.net",
	"metadata.google.internal",
	"169.254.169.254",
	"10.0.0.0/8",
	"172.16.0.0/12",
	"192.168.0.0/16",
	"100.64.0.0/10",
}

var systemTrustFiles = []string{
	"/etc/ssl/certs/ca-certificates.crt",
	"/etc/pki/tls/certs/ca-bundle.crt",
	"/etc/ssl/ca-bundle.pem",
	"/etc/ssl/cert.pem",
}

func systemTrust() *x509.CertPool {
	pool := x509.NewCertPool()
	for _, path := range systemTrustFiles {
		data, err := readRegularFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil {
			pool.AppendCertsFromPEM(data)
		}
		break
	}
	return pool
}

type airlockFiles struct {
	bundle      string
	wgetrc      string
	curlrc      string
	proxyRoots  string
	proxyCAPath string
}

func envValue(environ []string, key string) string {
	value := ""
	for _, e := range environ {
		if k, v, ok := strings.Cut(e, "="); ok && k == key {
			value = v
		}
	}
	return value
}

func envHas(environ []string, key string) bool {
	return slices.ContainsFunc(environ, func(e string) bool {
		k, _, ok := strings.Cut(e, "=")
		return ok && k == key
	})
}

func airlockRootParts(environ []string) (string, [2]string) {
	base := envValue(environ, "XDG_RUNTIME_DIR")
	if base == "" {
		base = envValue(environ, "TMPDIR")
	}
	if base != "" {
		return base, [2]string{"agent-secrets", "airlock"}
	}
	return os.TempDir(), [2]string{"agent-secrets-" + strconv.Itoa(os.Getuid()), "airlock"}
}

func makeAirlockRoot(environ []string) (string, error) {
	base, elements := airlockRootParts(environ)
	root := base
	for _, element := range elements {
		root = filepath.Join(root, element)
		if err := os.Mkdir(root, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return "", fmt.Errorf("make the airlock directory: %w", err)
		}
		if err := checkAirlockRoot(root); err != nil {
			return "", err
		}
	}
	return root, nil
}

const airlockBuildPrefix = ".building-"

const airlockBuildLifetime = time.Hour

func writeProxyFiles(own, command []string, release *AirlockRelease, grantID string, expiresAt *time.Time, direct bool) (airlockFiles, error) {
	if grantID == "" || grantID == "." || grantID == ".." || grantID != filepath.Base(grantID) {
		return airlockFiles{}, errors.New("the grant id the broker answered is not a single path element (not printed), so its airlock files have nowhere to go")
	}
	root, err := makeAirlockRoot(own)
	if err != nil {
		return airlockFiles{}, err
	}
	key, err := proxyTrustDirKey(root)
	if err != nil {
		return airlockFiles{}, err
	}
	tidyAirlockDirs(root, grantID, time.Now())

	build, err := os.MkdirTemp(root, airlockBuildPrefix)
	if err != nil {
		return airlockFiles{}, fmt.Errorf("make the airlock directory: %w", err)
	}
	defer os.RemoveAll(build)
	if err := os.Chmod(build, 0o700); err != nil {
		return airlockFiles{}, fmt.Errorf("make the airlock directory private: %w", err)
	}

	bundle, wgetrcLines := trustBundle(command, release.CACertificate), commandWgetrcLines(command)
	var curlrcKey, proxyRoots []byte
	if direct {
		curlrcKey = curlrcFor("", "")
		proxyRoots = withFinalNewline([]byte(release.CACertificate))
	}
	dir := filepath.Join(root, proxyTrustDirName(key, grantID, bundle, wgetrcLines, curlrcKey, proxyRoots))
	files := airlockFiles{bundle: filepath.Join(dir, "ca-bundle.pem"), wgetrc: filepath.Join(dir, "wgetrc")}
	if err := writeFileAtomic(filepath.Join(build, "ca-bundle.pem"), bundle); err != nil {
		return airlockFiles{}, fmt.Errorf("write the trust bundle: %w", err)
	}
	if err := writeFileAtomic(filepath.Join(build, "wgetrc"), wgetrcFor(wgetrcLines, files.bundle)); err != nil {
		return airlockFiles{}, fmt.Errorf("write the wgetrc: %w", err)
	}
	if direct {
		files.proxyRoots, files.proxyCAPath, files.curlrc = filepath.Join(dir, proxyRootsName), filepath.Join(dir, proxyCAPathName), filepath.Join(dir, curlrcName)
		if err := writeFileAtomic(filepath.Join(build, proxyRootsName), proxyRoots); err != nil {
			return airlockFiles{}, fmt.Errorf("write the airlock's roots: %w", err)
		}
		if err := os.Mkdir(filepath.Join(build, proxyCAPathName), 0o700); err != nil {
			return airlockFiles{}, fmt.Errorf("make the empty proxy CA directory: %w", err)
		}
		if err := writeFileAtomic(filepath.Join(build, curlrcName), curlrcFor(files.proxyRoots, files.proxyCAPath)); err != nil {
			return airlockFiles{}, fmt.Errorf("write the curlrc: %w", err)
		}
	}
	if err := writeFileAtomic(filepath.Join(build, "expires"), []byte(expiresText(expiresAt))); err != nil {
		return airlockFiles{}, fmt.Errorf("write the airlock expiry: %w", err)
	}
	if err := os.Rename(build, dir); err != nil {
		if _, statErr := os.Stat(filepath.Join(dir, "expires")); statErr != nil {
			return airlockFiles{}, fmt.Errorf("put the airlock directory in place: %w", err)
		}
	}
	return files, nil
}

func checkAirlockRoot(root string) error {
	info, err := os.Lstat(root)
	if err != nil {
		return fmt.Errorf("read the airlock directory %s: %w", root, err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("the airlock directory %s is a symbolic link, so its files would go wherever whoever made the link pointed it; remove it", root)
	}
	if !info.IsDir() {
		return fmt.Errorf("the airlock directory %s is not a directory, so the grant's files have nowhere to go; remove it", root)
	}
	if uid, ok := fileowner.Of(info); ok && uid != os.Getuid() {
		return fmt.Errorf("the airlock directory %s is owned by uid %d, not this user (uid %d), so the trust bundle written there is one its owner can replace; remove it, or run as its owner", root, uid, os.Getuid())
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("the airlock directory %s is mode %04o, which lets other users write the trust bundle this command verifies its direct calls against; run: chmod 700 %s", root, perm, root)
	}
	return nil
}

func expiresText(expiresAt *time.Time) string {
	if expiresAt == nil {
		return ""
	}
	return expiresAt.Format(time.RFC3339)
}

func tidyAirlockDirs(root, keep string, now time.Time) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			if entry.Type().IsRegular() && strings.HasPrefix(entry.Name(), proxyTrustKeyTempPrefix) {
				if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) > airlockBuildLifetime {
					_ = os.Remove(filepath.Join(root, entry.Name()))
				}
			}
			continue
		}
		if grant, ok := proxyTrustDirGrant(entry.Name()); ok && grant == keep {
			continue
		}
		dir := filepath.Join(root, entry.Name())
		if strings.HasPrefix(entry.Name(), airlockBuildPrefix) {
			if info, err := entry.Info(); err == nil && now.Sub(info.ModTime()) > airlockBuildLifetime {
				_ = os.RemoveAll(dir)
			}
			continue
		}
		if airlockDirWorthKeeping(dir, now) {
			continue
		}
		_ = os.RemoveAll(dir)
	}
}

func airlockDirWorthKeeping(dir string, now time.Time) bool {
	data, err := os.ReadFile(filepath.Join(dir, "expires"))
	if err != nil {
		return false
	}
	text := strings.TrimSpace(string(data))
	if text == "" {
		return true
	}
	expires, err := time.Parse(time.RFC3339, text)
	if err != nil {
		return false
	}
	return !expires.Before(now)
}

func trustBundle(environ []string, caPEM string) []byte {
	var bundle []byte
	var held [][]byte
	add := func(data []byte) {
		if slices.ContainsFunc(held, func(have []byte) bool { return bytes.Equal(have, data) }) {
			return
		}
		held = append(held, data)
		bundle = append(bundle, data...)
		if len(bundle) > 0 && !bytes.HasSuffix(bundle, []byte("\n")) {
			bundle = append(bundle, '\n')
		}
	}
	for _, key := range airlockBundleVars {
		if data, ok := readTrustFile(environ, key); ok {
			add(data)
		}
	}
	bundle = append(bundle, caPEM...)
	if !bytes.HasSuffix(bundle, []byte("\n")) {
		bundle = append(bundle, '\n')
	}
	return bundle
}

func proxyTrustDirName(key []byte, grantID string, bundle, wgetrcLines, curlrc, proxyRoots []byte) string {
	h := hmac.New(sha256.New, key)
	writeProxyTrustDirInput(h, bundle, wgetrcLines, curlrc, proxyRoots)
	return grantID + "." + hex.EncodeToString(h.Sum(nil))[:proxyTrustDirHashLen]
}

func writeProxyTrustDirInput(w io.Writer, bundle, wgetrcLines, curlrc, proxyRoots []byte) {
	parts := [][]byte{bundle, wgetrcLines}
	if curlrc != nil {
		parts = append(parts, []byte{1}, curlrc, proxyRoots)
	}
	for _, part := range parts {
		var length [8]byte
		binary.BigEndian.PutUint64(length[:], uint64(len(part)))
		w.Write(length[:])
		w.Write(part)
	}
}

const (
	proxyTrustKeyFile       = "dir-name.key"
	proxyTrustKeyLen        = 32
	proxyTrustKeyTempPrefix = ".key-"
)

var proxyTrustKeyLink = os.Link

func proxyTrustDirKey(root string) ([]byte, error) {
	path := filepath.Join(root, proxyTrustKeyFile)
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		if err := writeProxyTrustDirKey(root, path); err != nil {
			return nil, err
		}
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("read the airlock key %s: %w", path, err)
	}
	if uid, ok := fileOwner(info); ok && uid != os.Getuid() {
		return nil, fmt.Errorf("the airlock key %s is owned by uid %d, not this user (uid %d); remove it and run again", path, uid, os.Getuid())
	}
	refused := fmt.Errorf("the airlock key %s is not a %d-byte regular file that only this user can read; remove it and run again", path, proxyTrustKeyLen)
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 || info.Size() != proxyTrustKeyLen {
		return nil, refused
	}
	key, err := readRegularFile(path)
	if errors.Is(err, errNotRegular) || errors.Is(err, errFileTooLarge) || err == nil && len(key) != proxyTrustKeyLen {
		return nil, refused
	}
	if err != nil {
		return nil, fmt.Errorf("read the airlock key %s: %w", path, err)
	}
	return key, nil
}

func writeProxyTrustDirKey(root, path string) error {
	key := make([]byte, proxyTrustKeyLen)
	if _, err := rand.Read(key); err != nil {
		return fmt.Errorf("make the airlock key: %w", err)
	}
	temp, err := os.CreateTemp(root, proxyTrustKeyTempPrefix)
	if err != nil {
		return fmt.Errorf("write the airlock key: %w", err)
	}
	defer os.Remove(temp.Name())
	if err := temp.Chmod(0o600); err != nil {
		temp.Close()
		return fmt.Errorf("write the airlock key: %w", err)
	}
	if _, err := temp.Write(key); err != nil {
		temp.Close()
		return fmt.Errorf("write the airlock key: %w", err)
	}
	if err := temp.Sync(); err != nil {
		temp.Close()
		return fmt.Errorf("write the airlock key: %w", err)
	}
	if err := temp.Close(); err != nil {
		return fmt.Errorf("write the airlock key: %w", err)
	}
	err = proxyTrustKeyLink(temp.Name(), path)
	switch {
	case err == nil || errors.Is(err, os.ErrExist):
		return nil
	case errors.Is(err, errors.ErrUnsupported) || errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("put the airlock key in place: %w: the file system of %s takes no hard link, which the key is put in place with so that no run replaces another's; point XDG_RUNTIME_DIR or TMPDIR at a directory on another file system", err, root)
	default:
		return fmt.Errorf("put the airlock key in place: %w", err)
	}
}

const proxyTrustDirHashLen = 16

func proxyTrustDirGrant(name string) (string, bool) {
	i := len(name) - proxyTrustDirHashLen - 1
	if i < 1 || name[i] != '.' {
		return "", false
	}
	for _, c := range name[i+1:] {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return "", false
		}
	}
	return name[:i], true
}

func prepareProxyTrustForCommand(environ []string, released releasedEnv, release *AirlockRelease, grantID string, expiresAt *time.Time, stderr io.Writer) (airlockFiles, error) {
	command := released.command(environ)
	if released.tlsProxy == "" && proxyRootsTrusted(command, release.CACertificate, systemTrust) {
		return airlockFiles{}, nil
	}
	if released.bundleClash != nil {
		return airlockFiles{}, released.bundleClash
	}
	files, err := writeProxyFiles(environ, command, release, grantID, expiresAt, released.tlsProxy != "")
	if err != nil {
		return files, err
	}
	for _, key := range relativeTrustSettings(command) {
		into := "trust bundle"
		if key == "WGETRC" {
			into = "wgetrc"
		}
		fmt.Fprintf(stderr, "agent-secrets: %s is a relative path, resolved for the %s from the directory the command starts in\n", key, into)
	}
	return files, nil
}

func relativeTrustSettings(environ []string) []string {
	var relative []string
	for _, key := range append(slices.Clone(airlockBundleVars), "WGETRC") {
		if named := envValue(environ, key); named != "" && !filepath.IsAbs(named) {
			relative = append(relative, key)
		}
	}
	return relative
}

func readTrustFile(environ []string, key string) ([]byte, bool) {
	var candidates []string
	if named := envValue(environ, key); named != "" {
		candidates = append(candidates, named)
	}
	if key == "SSL_CERT_FILE" {
		candidates = append(candidates, systemTrustFiles...)
	}
	for _, path := range candidates {
		if data, err := readTrustSource(path); err == nil {
			return data, true
		}
	}
	return nil, false
}

func commandWgetrcLines(environ []string) []byte {
	named := envValue(environ, "WGETRC")
	if named == "" {
		return nil
	}
	data, err := readTrustSource(named)
	if err != nil {
		return nil
	}
	if len(data) > 0 && !bytes.HasSuffix(data, []byte("\n")) {
		data = append(data, '\n')
	}
	return data
}

func wgetrcFor(inherited []byte, bundle string) []byte {
	return append(slices.Clone(inherited), "ca_certificate = "+bundle+"\n"...)
}

const (
	curlrcName      = ".curlrc"
	proxyRootsName  = "airlock-roots.pem"
	proxyCAPathName = "airlock-capath"
)

func withFinalNewline(data []byte) []byte {
	if len(data) > 0 && !bytes.HasSuffix(data, []byte("\n")) {
		return append(data, '\n')
	}
	return data
}

var curlEscapes = strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`, "\r", `\r`, "\t", `\t`, "\v", `\v`)

func curlQuoted(s string) string {
	return `"` + curlEscapes.Replace(s) + `"`
}

func curlrcFor(proxyRoots, proxyCAPath string) []byte {
	return []byte("proxy-cacert = " + curlQuoted(proxyRoots) + "\nproxy-capath = " + curlQuoted(proxyCAPath) + "\n")
}

var airlockBundleVars = []string{
	"SSL_CERT_FILE",
	"CURL_CA_BUNDLE",
	"REQUESTS_CA_BUNDLE",
	"NODE_EXTRA_CA_CERTS",
	"GIT_SSL_CAINFO",
	"CLOUDSDK_CORE_CUSTOM_CA_CERTS_FILE",
	"AWS_CA_BUNDLE",
	"GRPC_DEFAULT_SSL_ROOTS_FILE_PATH",
}

const airlockTLSURLVar = "CIPHER_AIRLOCK_TLS_URL"

const (
	gitProxyCAVar = "GIT_PROXY_SSL_CAINFO"
	curlHomeVar   = "CURL_HOME"
)

var airlockTLSTrustVars = []string{gitProxyCAVar, curlHomeVar}

func airlockTLSProxy(environ []string) (string, error) {
	value := envValue(environ, airlockTLSURLVar)
	if value == "" {
		return "", nil
	}
	parsed, err := url.Parse(value)
	if err != nil || parsed.Scheme != "https" || "https://"+parsed.Host != value || !dnsName(parsed.Hostname()) || !originPort(parsed.Host) {
		return "", refuseRelease("%s is not https://HOST or https://HOST:PORT, where HOST is a DNS name and PORT is 1 to 65535 (its value is not printed), so the command has no airlock proxy to use", airlockTLSURLVar)
	}
	return parsed.Host, nil
}

const dnsLabelBytes = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-"

func dnsName(host string) bool {
	if len(host) > 253 {
		return false
	}
	labels := strings.Split(host, ".")
	for _, label := range labels {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' || strings.Trim(label, dnsLabelBytes) != "" {
			return false
		}
	}
	last := strings.ToLower(labels[len(labels)-1])
	digits, isHex := strings.CutPrefix(last, "0x")
	return strings.Trim(last, "0123456789") != "" && !(isHex && strings.Trim(digits, "0123456789abcdef") == "")
}

func originPort(host string) bool {
	_, port, found := strings.Cut(host, ":")
	if !found {
		return true
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535 && strconv.Itoa(n) == port
}

var airlockProxyVars = []airlockProxyVar{
	{"HTTPS_PROXY", holdsProxy},
	{"https_proxy", holdsProxy},
	{"NO_PROXY", holdsNoProxy},
	{"no_proxy", holdsNoProxy},
	{"NODE_USE_ENV_PROXY", holdsNodeSwitch},
}

type airlockProxyVar struct {
	name  string
	holds proxyVarHolds
}

type proxyVarHolds int

const (
	holdsProxy proxyVarHolds = iota
	holdsNoProxy
	holdsNodeSwitch
)

func isAirlockProxyVar(variable string) bool {
	return slices.ContainsFunc(airlockProxyVars, func(v airlockProxyVar) bool { return v.name == variable })
}

func airlockVars(environ []string, released releasedEnv, release *AirlockRelease, files airlockFiles) (map[string]string, error) {
	proxy, err := released.proxyURL(release)
	if err != nil {
		return nil, err
	}
	plan := released.gitPlan
	if files.bundle != "" {
		plan = plan.withBundle()
	}
	git := gitProxyPairs(plan, released.inheritedGit, proxy)
	vars := make(map[string]string, len(airlockProxyVars)+len(airlockBundleVars)+1+len(airlockTLSTrustVars)+len(git))
	holds := [...]string{holdsProxy: proxy, holdsNoProxy: airlockNoProxy(environ, release), holdsNodeSwitch: "1"}
	for _, v := range airlockProxyVars {
		vars[v.name] = holds[v.holds]
	}
	if files.bundle != "" {
		for _, key := range airlockBundleVars {
			vars[key] = files.bundle
		}
		vars["WGETRC"] = files.wgetrc
	}
	if files.proxyRoots != "" {
		vars[gitProxyCAVar] = files.proxyRoots
	}
	if files.curlrc != "" {
		vars[curlHomeVar] = filepath.Dir(files.curlrc)
	}
	maps.Copy(vars, git)
	return vars, nil
}

func airlockProxyURL(release *AirlockRelease) (string, error) {
	return (releasedEnv{}).proxyURL(release)
}

const managedAirlockRelayCommand = "internal-managed-airlock-relay"

type managedRelayConfig struct {
	TLSProxy, ProxyUser, ProxyPassword, CACertificate string
}

type managedRelayReply struct {
	Proxy, Error string
}

func hasControllingTerminal() bool {
	tty, err := os.Open("/dev/tty")
	if err != nil {
		return false
	}
	_ = tty.Close()
	return true
}

func startManagedAirlockRelay(ctx context.Context, released releasedEnv, release *AirlockRelease) (string, func(), error) {
	cannotStart := errors.New("the local managed pod airlock could not start")
	executable, err := os.Executable()
	if err != nil {
		return "", nil, cannotStart
	}
	config, err := json.Marshal(managedRelayConfig{released.tlsProxy, released.proxyUser, release.ProxyPassword, release.CACertificate})
	if err != nil {
		return "", nil, cannotStart
	}
	cmd := exec.CommandContext(ctx, executable, managedAirlockRelayCommand, strconv.Itoa(os.Getpid()))
	detachManagedRelay(cmd)
	procgroup.EndWithParent(cmd)
	cmd.Stdin = bytes.NewReader(config)
	replyPipe, err := cmd.StdoutPipe()
	if err != nil {
		return "", nil, cannotStart
	}
	defer replyPipe.Close()
	if err := cmd.Start(); err != nil {
		return "", nil, cannotStart
	}
	stop := func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}
	var reply managedRelayReply
	if err := json.NewDecoder(replyPipe).Decode(&reply); err != nil {
		stop()
		return "", nil, cannotStart
	}
	if reply.Error != "" {
		stop()
		return "", nil, errors.New(reply.Error)
	}
	if reply.Proxy == "" {
		stop()
		return "", nil, cannotStart
	}
	return reply.Proxy, stop, nil
}

func runManagedAirlockRelay(parent string) int {
	pid, err := strconv.Atoi(parent)
	if err != nil || os.Getppid() != pid {
		return 1
	}
	var config managedRelayConfig
	if err := json.NewDecoder(os.Stdin).Decode(&config); err != nil {
		return 1
	}
	_ = os.Stdin.Close()
	proxy, stop, err := managedAirlockRelay(context.Background(), releasedEnv{
		tlsProxy: config.TLSProxy, proxyUser: config.ProxyUser,
	}, &AirlockRelease{ProxyPassword: config.ProxyPassword, CACertificate: config.CACertificate})
	if err != nil {
		_ = json.NewEncoder(os.Stdout).Encode(managedRelayReply{Error: err.Error()})
		return 1
	}
	defer stop()
	if err := json.NewEncoder(os.Stdout).Encode(managedRelayReply{Proxy: proxy}); err != nil {
		return 1
	}
	_ = os.Stdout.Close()
	tick := time.NewTicker(250 * time.Millisecond)
	defer tick.Stop()
	for os.Getppid() == pid {
		<-tick.C
	}
	return 0
}

func managedAirlockRelay(ctx context.Context, released releasedEnv, release *AirlockRelease) (string, func(), error) {
	if released.tlsProxy == "" {
		return "", nil, fmt.Errorf("the managed pod's airlock needs %s for its TLS proxy", airlockTLSURLVar)
	}
	if token, err := managedPodToken(); err != nil || token == "" {
		return "", nil, errors.New("the managed pod has no readable projected token for its airlock")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(release.CACertificate)) {
		return "", nil, errors.New("the broker returned no certificate for its managed pod airlock")
	}
	address := released.tlsProxy
	if _, _, err := net.SplitHostPort(address); err != nil {
		address = net.JoinHostPort(address, "443")
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, errors.New("the local managed pod airlock could not listen")
	}
	ctx, cancel := context.WithCancel(ctx)
	password := rand.Text()
	localAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("cipher:"+password))
	upstreamAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(released.proxyUser+":"+release.ProxyPassword))
	dial := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 10 * time.Second}, Config: &tls.Config{
		RootCAs: roots, MinVersion: tls.VersionTLS12, NextProtos: []string{"http/1.1"},
	}}
	server := &http.Server{ReadHeaderTimeout: 10 * time.Second, MaxHeaderBytes: 32 << 10}
	server.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || !hmac.Equal([]byte(r.Header.Get("Proxy-Authorization")), []byte(localAuth)) {
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		relayManagedConnect(ctx, w, r, dial, address, upstreamAuth)
	})
	go func() { _ = server.Serve(ln) }()
	local := url.URL{Scheme: "http", Host: ln.Addr().String(), User: url.UserPassword("cipher", password)}
	return local.String(), func() {
		cancel()
		_ = server.Close()
	}, nil
}

func relayManagedConnect(ctx context.Context, w http.ResponseWriter, r *http.Request, dial *tls.Dialer, address, auth string) {
	token, err := managedPodToken()
	if err != nil || token == "" {
		w.WriteHeader(http.StatusProxyAuthRequired)
		return
	}
	dialCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	remote, err := dial.DialContext(dialCtx, "tcp", address)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	defer remote.Close()
	stopRemote := context.AfterFunc(ctx, func() { _ = remote.Close() })
	defer stopRemote()
	_ = remote.SetDeadline(time.Now().Add(20 * time.Second))
	connect := &http.Request{Method: http.MethodConnect, URL: &url.URL{Opaque: r.Host}, Host: r.Host, Header: make(http.Header)}
	connect.Header.Set("Proxy-Authorization", auth)
	connect.Header.Set(oauthwire.ManagedPodProofHeader, token)
	if err := connect.Write(remote); err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	incoming := bufio.NewReader(remote)
	response, err := http.ReadResponse(incoming, connect)
	if err != nil {
		w.WriteHeader(http.StatusBadGateway)
		return
	}
	if response.StatusCode != http.StatusOK {
		_ = response.Body.Close()
		w.WriteHeader(response.StatusCode)
		return
	}
	_ = remote.SetDeadline(time.Time{})
	local, stream, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return
	}
	defer local.Close()
	stopLocal := context.AfterFunc(ctx, func() { _ = local.Close() })
	defer stopLocal()
	if _, err := stream.WriteString("HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil || stream.Flush() != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		_, _ = io.Copy(remote, stream)
		if half, ok := remote.(interface{ CloseWrite() error }); ok {
			_ = half.CloseWrite()
		}
		close(done)
	}()
	_, _ = io.Copy(local, incoming)
	_ = local.Close()
	_ = remote.Close()
	<-done
}

func airlockCommandUser() string {
	host, _ := os.Hostname()
	session := cmp.Or(requestSessionID(), os.Getenv("LEGION_SESSION_ID"))
	return cipheraddr.AirlockProxyUserFor(session, host, rand.Text())
}

func (r releasedEnv) proxyURL(release *AirlockRelease) (string, error) {
	if r.localProxy != "" {
		return r.localProxy, nil
	}
	user := url.UserPassword(cmp.Or(r.proxyUser, cipheraddr.AirlockProxyUser), release.ProxyPassword)
	if r.tlsProxy != "" {
		direct := url.URL{Scheme: "https", User: user, Host: r.tlsProxy}
		return direct.String(), nil
	}
	parsed, err := url.Parse(release.ProxyURL)
	if err != nil {
		return "", errors.New("the broker's airlock proxy URL (proxy_url) is not a URL")
	}
	if parsed.Host == "" {
		return "", errors.New("the broker's airlock proxy URL (proxy_url) names no host")
	}
	parsed.User = user
	return parsed.String(), nil
}

const (
	gitConfigCountVar      = "GIT_CONFIG_COUNT"
	gitConfigKeyPrefix     = "GIT_CONFIG_KEY_"
	gitConfigValuePrefix   = "GIT_CONFIG_VALUE_"
	gitConfigParametersVar = "GIT_CONFIG_PARAMETERS"
)

const gitConfigMaxCount = math.MaxInt32

const githubHost = "github.com"

const githubURL = "https://" + githubHost + "/"

const githubOwnerStarts = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

const gitRouteProbeURL = githubURL + "a"

const gitRouteProbeWait = 10 * time.Second

const gitPlaceholderVar = "CIPHER_GIT_PLACEHOLDER"

func gitProxyPairs(plan gitPlan, inherited inheritedGitConfig, proxy string) map[string]string {
	pairs := plan.pairs()
	vars := make(map[string]string, 2*pairs+2)
	if len(plan.githubHosts) > 0 {
		vars[gitPlaceholderVar] = plan.placeholder
	}
	if !inherited.takes || pairs == 0 {
		return vars
	}
	n := inherited.count
	add := func(key, value string) {
		index := strconv.Itoa(n)
		vars[gitConfigKeyPrefix+index], vars[gitConfigValuePrefix+index] = key, value
		n++
	}
	for _, host := range plan.hosts {
		add("http.https://"+host+"/.proxy", proxy)
		add("http.https://"+host+"/.proxyAuthMethod", gitProxyAuthMethod)
	}
	for _, host := range plan.githubHosts {
		key := "credential.https://" + host + ".helper"
		add(key, "")
		add(key, gitCredentialHelper)
	}
	if plan.keepsGitHub {
		for _, start := range githubOwnerStarts {
			prefix := githubURL + string(start)
			add("url."+prefix+".insteadOf", prefix)
		}
	}
	vars[gitConfigCountVar] = strconv.Itoa(n)
	return vars
}

type gitPlan struct {
	hosts       []string
	githubHosts []string
	placeholder string
	routed      bool
	keepsGitHub bool
}

func planGitPairs(hosts, githubHosts []string, placeholder string, routed bool) gitPlan {
	folded := foldedHosts(hosts)
	return gitPlan{hosts: folded, githubHosts: foldedHosts(githubHosts), placeholder: placeholder, routed: routed,
		keepsGitHub: routed && proxyrules.HostBound(folded, githubHost)}
}

func (p gitPlan) withBundle() gitPlan {
	p.keepsGitHub = p.routed
	return p
}

func (p gitPlan) pairs() int {
	pairs := 2*len(p.hosts) + 2*len(p.githubHosts)
	if p.keepsGitHub {
		pairs += len(githubOwnerStarts)
	}
	return pairs
}

func gitHubRouted(environ []string) bool {
	git := commandOnPath(environ, "git")
	if git == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), gitRouteProbeWait)
	defer cancel()
	cmd := exec.CommandContext(ctx, git, "ls-remote", "--get-url", gitRouteProbeURL)
	cmd.Env = environ
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return false
	}
	target, err := url.Parse(strings.TrimSpace(string(out)))
	return err == nil && target.Scheme == "https" && target.Hostname() != "" && !strings.EqualFold(target.Hostname(), githubHost)
}

func commandOnPath(environ []string, name string) string {
	for _, dir := range filepath.SplitList(envValue(environ, "PATH")) {
		if !filepath.IsAbs(dir) {
			continue
		}
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
			return candidate
		}
	}
	return ""
}

const gitProxyAuthMethod = "basic"

func foldedHosts(hosts []string) []string {
	folded := make([]string, len(hosts))
	for i, host := range hosts {
		folded[i] = fold.ASCII(host)
	}
	slices.Sort(folded)
	return slices.Compact(folded)
}

func githubPlaceholder(held AirlockName) (string, bool) {
	if len(held.Slots) != 1 || !slices.ContainsFunc(held.Hosts, func(host string) bool { return fold.ASCII(host) == githubHost }) {
		return "", false
	}
	for _, placeholder := range held.Slots {
		if placeholder == held.Value {
			return placeholder, true
		}
	}
	return "", false
}

const gitCredentialHelper = `!f() { test "$1" = get && printf 'username=x-access-token\npassword=%s\n' "$` + gitPlaceholderVar + `"; }; f`

var gitUncarried = []struct{ char, words string }{{"\n", "a newline"}, {"\x00", "a NUL"}, {"\r", "a carriage return"}}

type inheritedGitConfig struct {
	count int
	takes bool
}

func readInheritedGitConfig(environ []string) inheritedGitConfig {
	count, takes := gitConfigCount(envValue(environ, gitConfigCountVar))
	return inheritedGitConfig{count: count, takes: takes}
}

func gitConfigCount(value string) (int, bool) {
	digits := strings.TrimLeft(value, " \t\n\v\f\r")
	negative := false
	if digits != "" && (digits[0] == '+' || digits[0] == '-') {
		negative, digits = digits[0] == '-', digits[1:]
	}
	if digits == "" || strings.TrimLeft(digits, "0123456789") != "" {
		return 0, value == ""
	}
	n, err := strconv.ParseUint(digits, 10, 64)
	if err != nil {
		return 0, false
	}
	if negative {
		n = -n
	}
	if n > gitConfigMaxCount {
		return 0, false
	}
	return int(n), true
}

func gitPairIndex(variable string) (int, bool) {
	digits, ok := strings.CutPrefix(variable, gitConfigKeyPrefix)
	if !ok {
		digits, ok = strings.CutPrefix(variable, gitConfigValuePrefix)
	}
	if !ok || digits == "" || strings.TrimLeft(digits, "0123456789") != "" || (len(digits) > 1 && digits[0] == '0') {
		return 0, false
	}
	index, err := strconv.Atoi(digits)
	return index, err == nil
}

func (g inheritedGitConfig) fits(pairs int) bool { return pairs <= gitConfigMaxCount-g.count }

func (g inheritedGitConfig) keeps(environ []string, variable string) bool {
	if !envHas(environ, variable) {
		return false
	}
	index, pair := gitPairIndex(variable)
	switch {
	case variable == gitConfigParametersVar:
		return true
	case !g.takes:
		return pair || variable == gitConfigCountVar
	default:
		return pair && index < g.count
	}
}

func (g inheritedGitConfig) writes(variable string, pairs int) bool {
	if !g.takes {
		return false
	}
	if variable == gitConfigCountVar {
		return true
	}
	index, pair := gitPairIndex(variable)
	return pair && (index < g.count || index-g.count < pairs)
}

func airlockNoProxy(environ []string, release *AirlockRelease) string {
	inherited := envValue(environ, "no_proxy")
	if inherited == "" {
		inherited = envValue(environ, "NO_PROXY")
	}
	var bound []string
	for _, held := range release.Names {
		bound = append(bound, held.Hosts...)
	}

	entries := make([]string, 0, len(airlockFixedNoProxy)+8)
	pieces := strings.FieldsFunc(inherited, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
	for _, entry := range pieces {
		if entry == "*" || overlapsBoundHost(entry, bound) {
			continue
		}
		entries = append(entries, entry)
	}
	for _, entry := range airlockFixedNoProxy {
		if !overlapsBoundHost(entry, bound) {
			entries = append(entries, entry)
		}
	}
	if host := brokerHostname(strings.TrimSpace(envValue(environ, "AGENT_SECRETS_URL"))); host != "" && !overlapsBoundHost(host, bound) {
		entries = append(entries, host)
	}
	apiServer := envValue(environ, "KUBERNETES_SERVICE_HOST")
	if _, err := netip.ParseAddr(apiServer); err == nil && !overlapsBoundHost(apiServer, bound) {
		entries = append(entries, apiServer)
	}

	seen := make(map[string]bool, len(entries))
	out := entries[:0]
	for _, entry := range entries {
		key := strings.ToLower(entry)
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, entry)
	}
	return strings.Join(out, ",")
}

func brokerHostname(base string) string {
	parsed, err := url.Parse(base)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

func overlapsBoundHost(entry string, hosts []string) bool {
	e := noProxyHost(entry)
	if e == "" {
		return false
	}
	for _, host := range hosts {
		h := noProxyHost(host)
		if h == "" {
			continue
		}
		if h == e || strings.HasSuffix(h, "."+e) || strings.HasSuffix(e, "."+h) {
			return true
		}
	}
	return false
}

func noProxyHost(entry string) string {
	host := strings.ToLower(strings.TrimSpace(entry))
	host = strings.TrimPrefix(host, "*")
	host = strings.TrimPrefix(host, ".")
	if strings.HasPrefix(host, "[") {
		if end := strings.Index(host, "]"); end >= 0 {
			return host[1:end]
		}
		return host
	}
	if _, err := netip.ParseAddr(host); err == nil {
		return host
	}
	if colon := strings.LastIndex(host, ":"); colon >= 0 && !strings.Contains(host[colon+1:], ":") && !strings.Contains(host, "/") {
		if _, err := strconv.Atoi(host[colon+1:]); err == nil {
			host = host[:colon]
		}
	}
	return strings.TrimSuffix(host, ".")
}

type nameArg struct {
	Name, Variable string
	hasVariable    bool
}

func parseNameArgs(words []string) ([]nameArg, error) {
	args := make([]nameArg, len(words))
	for i, word := range words {
		name, variable, hasVariable := strings.Cut(word, "=")
		if name == "" {
			return nil, errors.New("a word before -- names no secret: each is NAME or NAME=VARIABLE")
		}
		args[i] = nameArg{Name: name, Variable: variable, hasVariable: hasVariable}
	}
	return args, nil
}

func bareNames(args []nameArg) []string {
	names := make([]string, len(args))
	for i, arg := range args {
		names[i] = arg.Name
	}
	return names
}

func kindLabel(name string) (string, bool) {
	label, _, dotted := strings.Cut(name, ".")
	return label, dotted
}

func firstDottedName(args []nameArg) string {
	for _, arg := range args {
		if _, dotted := kindLabel(arg.Name); dotted {
			return arg.Name
		}
	}
	return ""
}

func kindOf(name string, kinds []SettingsKind) (SettingsKind, bool) {
	label, dotted := kindLabel(name)
	if !dotted {
		return SettingsKind{}, false
	}
	i := slices.IndexFunc(kinds, func(k SettingsKind) bool { return k.Name == label })
	if i < 0 {
		return SettingsKind{}, false
	}
	return kinds[i], true
}

func refuseNameArgs(args []nameArg, kinds []SettingsKind, environ []string) error {
	for i, arg := range args {
		for _, other := range args[i+1:] {
			if other.Name == arg.Name {
				return fmt.Errorf("%s is named twice", arg.Name)
			}
		}
	}
	for i, arg := range args {
		kind, ok := kindOf(arg.Name, kinds)
		if !ok {
			continue
		}
		for _, other := range args[i+1:] {
			if otherKind, ok := kindOf(other.Name, kinds); ok && otherKind.Name == kind.Name {
				return fmt.Errorf("%s and %s are two secrets of the kind %s, and a run takes one secret of a kind, whatever its variable", arg.Name, other.Name, kind.Name)
			}
		}
	}
	claimedBy := map[string]string{}
	for _, arg := range args {
		for _, variable := range claims(arg, kinds) {
			first, claimed := claimedBy[variable]
			switch {
			case !claimed:
				claimedBy[variable] = arg.Name
			case first != arg.Name:
				return fmt.Errorf("%s and %s both claim %s", first, arg.Name, variableWords(variable))
			}
		}
	}
	oneName := []func(arg nameArg) error{
		func(arg nameArg) error {
			switch {
			case !arg.hasVariable:
				return nil
			case arg.Variable == "":
				return fmt.Errorf("%s= gives no variable after its =", arg.Name)
			case !proxyrules.ShellName(arg.Variable):
				return fmt.Errorf("the variable %s= gives is no shell variable name: letters, digits and _, the first not a digit %s", arg.Name, valueNotPrinted)
			}
			return nil
		},
		func(arg nameArg) error {
			if keptSessionVariable(environ, arg.Variable) {
				return fmt.Errorf("%s=%s names %s, which the command keeps as this session's own", arg.Name, arg.Variable, arg.Variable)
			}
			return nil
		},
		func(arg nameArg) error {
			if arg.Variable == gitPlaceholderVar {
				return fmt.Errorf("%s=%s names %s, which the run writes itself for git's credential helper", arg.Name, arg.Variable, arg.Variable)
			}
			return nil
		},
		func(arg nameArg) error {
			label, dotted := kindLabel(arg.Name)
			if _, ok := kindOf(arg.Name, kinds); dotted && !ok && arg.Variable == "" {
				return fmt.Errorf("%s is a dotted name, and %s is no kind the broker declares, so nothing names its variable: give it one as %s=VARIABLE", arg.Name, label, arg.Name)
			}
			return nil
		},
		func(arg nameArg) error {
			kind, ok := kindOf(arg.Name, kinds)
			if !ok || arg.Variable == "" {
				return nil
			}
			if variables := distinctVariables(kind.Variables); len(variables) > 1 {
				return fmt.Errorf("%s=%s: the kind %s declares %d variables (%s), and =VARIABLE takes the place of a kind's one variable", arg.Name, arg.Variable, kind.Name, len(variables), strings.Join(variables, ", "))
			}
			return nil
		},
	}
	for _, rule := range oneName {
		for _, arg := range args {
			if err := rule(arg); err != nil {
				return err
			}
		}
	}
	return nil
}

func claims(arg nameArg, kinds []SettingsKind) []string {
	switch {
	case arg.Variable != "":
		return []string{arg.Variable}
	case arg.hasVariable:
		return nil
	}
	if _, dotted := kindLabel(arg.Name); !dotted {
		return []string{arg.Name}
	}
	kind, _ := kindOf(arg.Name, kinds)
	return kind.Variables
}

func variableWords(variable string) string {
	if proxyrules.ShellName(variable) {
		return "the variable " + variable
	}
	return "one variable, which is no shell variable name " + valueNotPrinted
}

func distinctVariables(variables []string) []string {
	var distinct []string
	for _, v := range variables {
		if !slices.Contains(distinct, v) {
			distinct = append(distinct, v)
		}
	}
	return distinct
}

type releasedEnv struct {
	set          map[string]string
	drop         map[string]bool
	bundleClash  error
	gitPlan      gitPlan
	inheritedGit inheritedGitConfig
	tlsProxy     string
	proxyUser    string
	localProxy   string
}

func (r releasedEnv) command(environ []string) []string {
	command := make([]string, 0, len(environ)+len(r.set))
	for _, e := range environ {
		key, _, _ := strings.Cut(e, "=")
		if _, set := r.set[key]; !set && !r.drop[key] {
			command = append(command, e)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.set)) {
		command = append(command, name+"="+r.set[name])
	}
	return command
}

type releaseRefusal struct{ reason string }

func (r *releaseRefusal) Error() string { return r.reason }

func refuseRelease(format string, args ...any) error {
	return &releaseRefusal{fmt.Sprintf(format, args...)}
}

type awsSlotVariable struct{ variable, slot string }

var awsSlotVariables = []awsSlotVariable{
	{"AWS_ACCESS_KEY_ID", slotAWSAccessKeyID},
	{"AWS_SECRET_ACCESS_KEY", slotAWSSecretAccessKey},
	{"AWS_SESSION_TOKEN", slotAWSSessionToken},
}

func isAWSSlotVariable(variable string) bool {
	return slices.ContainsFunc(awsSlotVariables, func(v awsSlotVariable) bool { return v.variable == variable })
}

type filledVariable struct{ variable, holds string }

type releasedName struct {
	nameArg
	held    *AirlockName
	awsPair bool
	fills   []filledVariable
	drops   []string
}

func releasedNames(environ []string, git inheritedGitConfig, args []nameArg, values map[string]string, release *AirlockRelease) []releasedName {
	released := make(map[string]bool, len(values))
	for name := range values {
		released[name] = true
	}
	if release != nil {
		for name := range release.Names {
			released[name] = true
		}
	}
	ordered := make([]nameArg, 0, len(released))
	for _, arg := range args {
		if released[arg.Name] {
			ordered = append(ordered, arg)
			delete(released, arg.Name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(released)) {
		ordered = append(ordered, nameArg{Name: name})
	}
	names := make([]releasedName, len(ordered))
	for i, arg := range ordered {
		var held *AirlockName
		if release != nil {
			if entry, ok := release.Names[arg.Name]; ok {
				held = &entry
			}
		}
		names[i] = newReleasedName(environ, git, arg, values[arg.Name], held)
	}
	return names
}

func newReleasedName(environ []string, git inheritedGitConfig, arg nameArg, value string, held *AirlockName) releasedName {
	n := releasedName{nameArg: arg, held: held}
	if held == nil {
		_, dotted := kindLabel(arg.Name)
		switch {
		case arg.Variable != "":
			n.fill(arg.Variable, value)
		case !dotted:
			n.fill(arg.Name, value)
		}
		if arg.Variable == "" || (!keptSessionVariable(environ, arg.Name) && !git.keeps(environ, arg.Name)) {
			n.drop(arg.Name)
		}
	} else {
		n.drop(arg.Name)
		n.fillHeld()
		for _, variable := range held.Variables {
			n.drop(variable)
		}
	}
	for _, f := range n.fills {
		n.drop(f.variable)
	}
	return n
}

func (n *releasedName) fillHeld() {
	_, hasID := n.held.Slots[slotAWSAccessKeyID]
	_, hasSecret := n.held.Slots[slotAWSSecretAccessKey]
	if n.awsPair = hasID && hasSecret; n.awsPair {
		for _, v := range awsSlotVariables {
			n.drop(v.variable)
			if placeholder, ok := n.held.Slots[v.slot]; ok {
				n.fill(v.variable, placeholder)
			}
		}
	}
	if n.Variable != "" {
		if !n.awsPair {
			n.fill(n.Variable, n.held.Value)
		}
		return
	}
	for _, variable := range n.held.Variables {
		if !n.awsPair || !isAWSSlotVariable(variable) {
			n.fill(variable, n.held.Value)
		}
	}
	if proxyrules.ShellName(n.Name) {
		n.fill(n.Name, n.held.Value)
	}
}

func (n *releasedName) fill(variable, holds string) {
	if !slices.ContainsFunc(n.fills, func(f filledVariable) bool { return f.variable == variable }) {
		n.fills = append(n.fills, filledVariable{variable, holds})
	}
}

func (n *releasedName) drop(variable string) {
	if !slices.Contains(n.drops, variable) {
		n.drops = append(n.drops, variable)
	}
}

func (n releasedName) kindVariables() ([]string, bool) {
	if n.held == nil {
		return nil, false
	}
	set := slices.Compact(slices.Sorted(slices.Values(n.held.Variables)))
	return set, len(set) > 0
}

func keptSessionVariable(environ []string, variable string) bool {
	return sessionIdentityVars[variable] && envHas(environ, variable)
}

func releasedVariables(environ []string, args []nameArg, values map[string]string, release *AirlockRelease) (releasedEnv, error) {
	git := readInheritedGitConfig(environ)
	names := releasedNames(environ, git, args, values, release)
	filledBy := map[string]string{}
	for _, n := range names {
		for _, f := range n.fills {
			if first, filled := filledBy[f.variable]; filled {
				return releasedEnv{}, refuseRelease("%s and %s both fill %s", first, n.Name, variableWords(f.variable))
			}
			filledBy[f.variable] = n.Name
		}
	}
	for i, n := range names {
		set, ok := n.kindVariables()
		if !ok {
			continue
		}
		_, dotted := kindLabel(n.Name)
		for _, other := range names[i+1:] {
			otherSet, ok := other.kindVariables()
			if _, otherDotted := kindLabel(other.Name); ok && !(dotted && otherDotted) && slices.Equal(set, otherSet) {
				return releasedEnv{}, refuseRelease("%s and %s are two secrets of one kind, since the release names one set of variables for both (%s), and a run takes one secret of a kind, whatever its variable",
					n.Name, other.Name, strings.Join(distinctVariables(n.held.Variables), ", "))
			}
		}
	}
	type githubName struct {
		name, placeholder string
		hosts             []string
	}
	var hosts []string
	var github []githubName
	for _, n := range names {
		if n.held == nil {
			continue
		}
		hosts = append(hosts, n.held.Hosts...)
		if placeholder, ok := githubPlaceholder(*n.held); ok {
			github = append(github, githubName{n.Name, placeholder, n.held.Hosts})
		}
	}
	if len(github) > 1 {
		return releasedEnv{}, refuseRelease("%s and %s are two GitHub names, each bound to github.com with one placeholder, and git under one run takes one GitHub credential",
			github[0].name, github[1].name)
	}
	var githubHosts []string
	var placeholder string
	if len(github) == 1 {
		githubHosts, placeholder = github[0].hosts, github[0].placeholder
	}
	routed := release != nil && git.takes && gitHubRouted(environ)
	plan := planGitPairs(hosts, githubHosts, placeholder, routed)
	for _, n := range names {
		if n.held == nil || n.Variable == "" {
			continue
		}
		if n.awsPair {
			return releasedEnv{}, refuseRelease("%s=%s: %s is an AWS key pair, which goes in AWS_ACCESS_KEY_ID, AWS_SECRET_ACCESS_KEY and AWS_SESSION_TOKEN from its own slots, so it takes no =VARIABLE",
				n.Name, n.Variable, n.Name)
		}
		if variables := distinctVariables(n.held.Variables); len(variables) > 1 {
			return releasedEnv{}, refuseRelease("%s=%s: the release names %d variables for %s (%s), and =VARIABLE takes the place of a kind's one variable",
				n.Name, n.Variable, len(variables), n.Name, strings.Join(variables, ", "))
		}
	}
	for _, n := range names {
		if _, dotted := kindLabel(n.Name); n.held == nil && n.Variable == "" && dotted {
			return releasedEnv{}, refuseRelease("the release hands %s over as a value, and a dotted name names no variable of its own: give it one as %s=VARIABLE", n.Name, n.Name)
		}
	}
	for _, n := range names {
		if slices.Contains(n.drops, gitPlaceholderVar) {
			return releasedEnv{}, refuseRelease("%s would change %s, which the run writes itself for git's credential helper", n.Name, variableWords(gitPlaceholderVar))
		}
	}
	var tlsProxy string
	var bundleGitClash error
	if release != nil {
		var err error
		if tlsProxy, err = airlockTLSProxy(environ); err != nil {
			return releasedEnv{}, err
		}
		pairs, bundlePairs := plan.pairs(), plan.withBundle().pairs()
		for _, n := range names {
			for _, f := range n.fills {
				switch {
				case isAirlockProxyVar(f.variable):
					return releasedEnv{}, refuseRelease("%s would go in %s, which the run sets itself for the airlock's proxy", n.Name, variableWords(f.variable))
				case f.variable == gitConfigParametersVar || git.keeps(environ, f.variable):
					return releasedEnv{}, refuseRelease("%s would change %s, which the command keeps as git's own configuration", n.Name, variableWords(f.variable))
				case git.writes(f.variable, pairs):
					return releasedEnv{}, refuseRelease("%s would go in %s, which the run sets itself for git", n.Name, variableWords(f.variable))
				case bundleGitClash == nil && git.writes(f.variable, bundlePairs):
					bundleGitClash = refuseRelease("%s would go in %s, which the run sets itself for git when it writes the trust bundle", n.Name, variableWords(f.variable))
				}
			}
			for _, variable := range n.drops {
				switch {
				case keptSessionVariable(environ, variable):
					return releasedEnv{}, refuseRelease("%s would change %s, which the command keeps as this session's own", n.Name, variableWords(variable))
				case git.keeps(environ, variable):
					return releasedEnv{}, refuseRelease("%s would change %s, which the command keeps as git's own configuration", n.Name, variableWords(variable))
				}
			}
		}
		for _, n := range github {
			for _, uncarried := range gitUncarried {
				if strings.Contains(n.placeholder, uncarried.char) {
					return releasedEnv{}, refuseRelease("%s is a GitHub name whose placeholder holds %s, which git's credential protocol cannot carry", n.name, uncarried.words)
				}
			}
		}
		if git.takes && !git.fits(pairs) {
			return releasedEnv{}, gitCountRefusal(git.count, pairs)
		}
		if bundleGitClash == nil && git.takes && !git.fits(bundlePairs) {
			bundleGitClash = gitCountRefusal(git.count, bundlePairs)
		}
	}
	released := releasedEnv{set: make(map[string]string, len(filledBy)), drop: make(map[string]bool, len(filledBy)), gitPlan: plan, inheritedGit: git, tlsProxy: tlsProxy}
	for _, n := range names {
		for _, f := range n.fills {
			released.set[f.variable] = f.holds
			pointed := f.variable == "WGETRC" || slices.Contains(airlockBundleVars, f.variable) || tlsProxy != "" && slices.Contains(airlockTLSTrustVars, f.variable)
			if release != nil && released.bundleClash == nil && pointed {
				released.bundleClash = refuseRelease("%s would go in %s, which the run points at the trust bundle it writes", n.Name, variableWords(f.variable))
			}
		}
		for _, variable := range n.drops {
			released.drop[variable] = true
		}
	}
	if released.bundleClash == nil {
		released.bundleClash = bundleGitClash
	}
	return released, nil
}

func gitCountRefusal(count, pairs int) error {
	return refuseRelease("the inherited GIT_CONFIG_COUNT of %d leaves no room for the %d pairs the run writes for git, which reads at most %d",
		count, pairs, gitConfigMaxCount)
}
