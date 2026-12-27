package singlenode

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/pgdsn"
)

const (
	dispatchBinary     = "/usr/local/bin/envoy-dispatch"
	dispatchData       = "/home/envoy/.local/share/dispatch"
	dispatchNATSToken  = "/run/dispatch-nats"
	dispatchListener   = "/run/envoy-listener"
	guardFile          = "/run/envoy/installation/guard.json"
	publicationSetting = "ENVOY_INSTALLATION_PUBLICATION"
	guardTimeout       = time.Minute
)

var unrecordedEnvironment = []string{
	"PATH", "HOSTNAME", "TERM", "SHLVL", "_", "PWD", "OLDPWD", "ENVOY_INSTALLATION_STATE", "DISPATCH_REQUIRE_KNOWN_SCHEMA",
}

type guardMount struct {
	Root       string `json:"root"`
	Filesystem string `json:"filesystem"`
	ReadOnly   bool   `json:"read_only"`
	UID        uint32 `json:"uid"`
	GID        uint32 `json:"gid"`
	Mode       uint32 `json:"mode"`
}

type guardState struct {
	Version            int                   `json:"version"`
	Environment        map[string]string     `json:"environment"`
	Identity           string                `json:"identity"`
	Mounts             map[string]guardMount `json:"mounts"`
	BrowserHost        string                `json:"browser_host"`
	BrowserPort        int                   `json:"browser_port"`
	BrowserApproved    bool                  `json:"browser_approved"`
	HostPortFloor      int                   `json:"host_port_floor"`
	AllowEmptyDatabase bool                  `json:"allow_empty_database"`
}

func environmentOf(environ []string) map[string]string {
	values := make(map[string]string, len(environ))
	for _, entry := range environ {
		if name, value, found := strings.Cut(entry, "="); found {
			values[name] = value
		}
	}
	return values
}

func guardMAC(key []byte, value string) string {
	mac := hmac.New(sha256.New, key)
	_, _ = io.WriteString(mac, value)
	return hex.EncodeToString(mac.Sum(nil))
}

func signingKey(environment map[string]string, dataDir string) ([]byte, error) {
	if setting := environment["DISPATCH_SIGNING_KEY"]; strings.TrimSpace(setting) != "" {
		return []byte(setting), nil
	}
	key, err := os.ReadFile(filepath.Join(dataDir, "signing-key"))
	if err != nil || len(key) == 0 {
		return nil, errors.New("the Dispatch signing identity is missing or unreadable")
	}
	return key, nil
}

func measureMounts(environment map[string]string, readOnly map[string]bool, mountinfo string) (map[string]guardMount, error) {
	readOnly = maps.Clone(readOnly)
	if socket := environment["DISPATCH_PROJECT_VISIBILITY_SOCKET"]; socket != "" {
		readOnly[filepath.Dir(socket)] = false
	}
	for entry := range strings.SplitSeq(environment["DISPATCH_OIDC_ISSUER_SOCKETS"], ",") {
		if _, socket, found := strings.Cut(entry, "="); found {
			readOnly[filepath.Dir(socket)] = true
		}
	}
	raw, err := os.ReadFile(mountinfo)
	if err != nil {
		return nil, fmt.Errorf("read the container's mounts: %w", err)
	}
	unescape := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	mounted := map[string]guardMount{}
	for line := range strings.Lines(string(raw)) {
		left, right, found := strings.Cut(line, " - ")
		fields, filesystem := strings.Fields(left), strings.Fields(right)
		if !found || len(fields) < 6 || len(filesystem) == 0 {
			continue
		}
		mounted[unescape.Replace(fields[4])] = guardMount{
			Root: unescape.Replace(fields[3]), Filesystem: filesystem[0],
			ReadOnly: slices.Contains(strings.Split(fields[5], ","), "ro"),
		}
	}
	measured := map[string]guardMount{}
	for _, path := range slices.Sorted(maps.Keys(readOnly)) {
		mount, found := mounted[path]
		switch {
		case !found:
			return nil, fmt.Errorf("%s is no mount of this container", path)
		case mount.ReadOnly != readOnly[path]:
			return nil, fmt.Errorf("the mount %s has read_only=%t, want %t", path, mount.ReadOnly, readOnly[path])
		case mount.Filesystem == "tmpfs" || mount.Filesystem == "ramfs":
			return nil, fmt.Errorf("the mount %s is on a %s, which a reboot empties", path, mount.Filesystem)
		}
		info, err := os.Lstat(path)
		if err != nil {
			return nil, fmt.Errorf("read the mount %s: %w", path, err)
		}
		owner, known := info.Sys().(*syscall.Stat_t)
		if !known || !info.IsDir() || info.Mode().Perm()&0o022 != 0 {
			return nil, fmt.Errorf("the mount %s must be a directory that no group and no other user can write", path)
		}
		if owned := int(owner.Uid) == os.Geteuid(); owned == readOnly[path] {
			return nil, fmt.Errorf("the mount %s is owned by uid %d, and Dispatch runs as uid %d", path, owner.Uid, os.Geteuid())
		}
		mount.UID, mount.GID, mount.Mode = owner.Uid, owner.Gid, uint32(owner.Mode&0o7777)
		measured[path] = mount
	}
	return measured, nil
}

func publicationOf(environment map[string]string) (string, int, error) {
	host, port := environment["DISPATCH_LISTEN_HOST"], environment["DISPATCH_PORT"]
	if publication := environment[publicationSetting]; publication != "" {
		var err error
		if host, port, err = net.SplitHostPort(publication); err != nil {
			return "", 0, fmt.Errorf("%s is not <address>:<port>", publicationSetting)
		}
	}
	number, err := strconv.Atoi(port)
	if err != nil || number < 1 || number > 65535 {
		return "", 0, fmt.Errorf("the browser port %q is no port", port)
	}
	return host, number, nil
}

func measureInstallation(environ []string, mounts map[string]guardMount, dataDir string) (guardState, error) {
	environment := environmentOf(environ)
	key, err := signingKey(environment, dataDir)
	if err != nil {
		return guardState{}, err
	}
	host, port, err := publicationOf(environment)
	if err != nil {
		return guardState{}, err
	}
	state := guardState{
		Version: 1, Environment: map[string]string{}, Identity: guardMAC(key, "installed dispatch identity"),
		Mounts: mounts, BrowserHost: host, BrowserPort: port,
	}
	for name, value := range environment {
		if !slices.Contains(unrecordedEnvironment, name) {
			state.Environment[name] = guardMAC(key, name+"\x00"+value)
		}
	}
	return state, nil
}

func measureThisContainer() (guardState, error) {
	readOnly := map[string]bool{dispatchData: false, dispatchNATSToken: true, dispatchListener: true}
	mounts, err := measureMounts(environmentOf(os.Environ()), readOnly, "/proc/self/mountinfo")
	if err != nil {
		return guardState{}, err
	}
	return measureInstallation(os.Environ(), mounts, dispatchData)
}

func (recorded guardState) refuses(actual guardState) error {
	if recorded.BrowserHost != actual.BrowserHost || recorded.BrowserPort != actual.BrowserPort {
		return fmt.Errorf("the browser is published on %s, and the installation records %s",
			net.JoinHostPort(actual.BrowserHost, strconv.Itoa(actual.BrowserPort)),
			net.JoinHostPort(recorded.BrowserHost, strconv.Itoa(recorded.BrowserPort)))
	}
	if !recorded.BrowserApproved {
		address := net.ParseIP(recorded.BrowserHost)
		if address == nil || !address.IsLoopback() || recorded.BrowserPort >= recorded.HostPortFloor {
			return fmt.Errorf("the browser's publication on %s needs an approval, or a loopback address and a port below %d",
				net.JoinHostPort(recorded.BrowserHost, strconv.Itoa(recorded.BrowserPort)), recorded.HostPortFloor)
		}
	}
	if recorded.Identity != actual.Identity {
		return errors.New("the signing identity is not the installation's")
	}
	names := map[string]string{}
	maps.Copy(names, recorded.Environment)
	maps.Copy(names, actual.Environment)
	for _, name := range slices.Sorted(maps.Keys(names)) {
		want, wanted := recorded.Environment[name]
		got, given := actual.Environment[name]
		if wanted != given || want != got {
			return fmt.Errorf("the setting %s is not the one the installation records", name)
		}
	}
	paths := map[string]guardMount{}
	maps.Copy(paths, recorded.Mounts)
	maps.Copy(paths, actual.Mounts)
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		if recorded.Mounts[path] != actual.Mounts[path] {
			return fmt.Errorf("the mount %s is not the one the installation records", path)
		}
	}
	return nil
}

func readGuard(path string) (guardState, error) {
	var state guardState
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return state, fmt.Errorf("there is no installation record %s; run single-node.sh install or adopt", path)
	}
	if err != nil {
		return state, fmt.Errorf("read the installation record: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o027 != 0 {
		return state, fmt.Errorf("the installation record %s must be a regular file of mode 0640 or stricter", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return state, fmt.Errorf("read the installation record: %w", err)
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return state, fmt.Errorf("decode the installation record: %w", err)
	}
	if state.Version != 1 {
		return state, fmt.Errorf("the installation record has version %d, and this image reads version 1", state.Version)
	}
	return state, nil
}

func readCredential(directory string) error {
	path := filepath.Join(directory, "token")
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("read the credential: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("the credential %s is not a regular file", path)
	}
	token, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read the credential: %w", err)
	}
	if strings.TrimSpace(string(token)) == "" {
		return fmt.Errorf("the credential %s is empty", path)
	}
	return nil
}

func dispatchEnvironment(environ []string) ([]string, error) {
	environment := environmentOf(environ)
	if directory := environment["ENVOY_ACCOUNT_TOKEN_DIR"]; directory != "" {
		if environment["ENVOY_ACCOUNT_TOKEN_FILE"] != "" {
			return nil, errors.New("ENVOY_ACCOUNT_TOKEN_DIR and ENVOY_ACCOUNT_TOKEN_FILE cannot both be set")
		}
		environment["ENVOY_ACCOUNT_TOKEN_FILE"] = filepath.Join(directory, "token")
	}
	if environment["ENVOY_ACCOUNT_TOKEN_FILE"] == "" {
		return nil, errors.New("no identity for Dispatch at the Envoy listener; set ENVOY_ACCOUNT_TOKEN_DIR")
	}
	if environment["NATS_SERVICE_TOKEN_FILE"] == "" {
		return nil, errors.New("no NATS credential for Dispatch; set DISPATCH_NATS_TOKEN_DIR")
	}
	for _, name := range []string{"ENVOY_ACCOUNT_TOKEN_DIR", "ENVOY_INSTALLATION_STATE", publicationSetting} {
		delete(environment, name)
	}
	environment["DISPATCH_REQUIRE_KNOWN_SCHEMA"] = "1"
	child := make([]string, 0, len(environment))
	for _, name := range slices.Sorted(maps.Keys(environment)) {
		child = append(child, name+"="+environment[name])
	}
	return child, nil
}

func databaseIsEmpty(ctx context.Context, address string) (bool, error) {
	if err := pgdsn.Refusal("DATABASE_URL", address); err != nil {
		return false, err
	}
	conn, err := pgx.Connect(ctx, address)
	if err != nil {
		return false, pgdsn.ConnectError("DATABASE_URL", address, err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var tables int
	err = conn.QueryRow(ctx, `select count(*) from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p') and n.nspname <> 'information_schema' and n.nspname !~ '^pg_'
		and not exists (select from pg_catalog.pg_depend d
			where d.classid = 'pg_catalog.pg_class'::regclass and d.objid = c.oid and d.deptype = 'e')`).Scan(&tables)
	if err != nil {
		return false, fmt.Errorf("count the tables of the Dispatch database: %w", err)
	}
	return tables == 0, nil
}

func writeSigningKey(dataDir string) error {
	entries, err := os.ReadDir(dataDir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if entry.Name() == "signing-key" {
			return nil
		}
	}
	if len(entries) > 0 {
		return fmt.Errorf("%s holds files and no signing-key, so its identity cannot be proved", dataDir)
	}
	key := make([]byte, 32)
	_, _ = rand.Read(key)
	return place(filepath.Join(dataDir, "signing-key"), []byte(base64.RawURLEncoding.EncodeToString(key)), owner{os.Geteuid(), os.Getegid()})
}

func checkInstallation(ctx context.Context, path string, log io.Writer) ([]string, error) {
	recorded, err := readGuard(path)
	if err != nil {
		return nil, err
	}
	actual, err := measureThisContainer()
	if err != nil {
		return nil, err
	}
	if err := recorded.refuses(actual); err != nil {
		return nil, fmt.Errorf("%w; change it through single-node.sh", err)
	}
	for _, directory := range []string{dispatchNATSToken, dispatchListener} {
		if err := readCredential(directory); err != nil {
			return nil, err
		}
	}
	child, err := dispatchEnvironment(os.Environ())
	if err != nil {
		return nil, err
	}
	checks := [][]string{{"config", "check"}, {"versions"}}
	if recorded.AllowEmptyDatabase {
		empty, err := databaseIsEmpty(ctx, os.Getenv("DATABASE_URL"))
		if err != nil {
			return nil, err
		}
		if empty {
			checks = checks[:1]
		}
	}
	for _, arguments := range checks {
		command := exec.CommandContext(ctx, dispatchBinary, arguments...)
		command.Env, command.Stdout, command.Stderr = child, log, log
		if err := command.Run(); err != nil {
			return nil, fmt.Errorf("envoy-dispatch %s: %w", strings.Join(arguments, " "), err)
		}
	}
	return child, nil
}

func dispatchGuardCommand(args []string, stdout, stderr io.Writer) int {
	action := ""
	if len(args) > 0 {
		action = args[0]
	}
	flags := flag.NewFlagSet("envoy-infra single-node dispatch-guard", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	path := flags.String("state", guardFile, "")
	known := slices.Contains([]string{"record", "check", "serve", "empty-database", "new-identity"}, action)
	if !known || flags.Parse(args[1:]) != nil || flags.NArg() > 0 {
		_, _ = fmt.Fprintf(stderr, "envoy-infra single-node dispatch-guard: the action is record, check, serve, empty-database or new-identity\n%s", usageText)
		return 2
	}
	refuse := func(err error) int {
		_, _ = fmt.Fprintf(stderr, "envoy-infra single-node dispatch-guard: refused: %v\n", err)
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), guardTimeout)
	defer cancel()
	switch action {
	case "empty-database":
		empty, err := databaseIsEmpty(ctx, os.Getenv("DATABASE_URL"))
		if err != nil {
			return refuse(err)
		}
		if !empty {
			return refuse(errors.New("the Dispatch database holds tables, so a fresh installation would give it another signing identity"))
		}
	case "new-identity":
		if strings.TrimSpace(os.Getenv("DISPATCH_SIGNING_KEY")) != "" {
			return 0
		}
		if err := writeSigningKey(dispatchData); err != nil {
			return refuse(err)
		}
	case "record":
		state, err := measureThisContainer()
		if err != nil {
			return refuse(err)
		}
		if err := json.NewEncoder(stdout).Encode(state); err != nil {
			return refuse(err)
		}
	case "check", "serve":
		child, err := checkInstallation(ctx, *path, stderr)
		if err != nil {
			return refuse(err)
		}
		if action == "serve" {
			return refuse(syscall.Exec(dispatchBinary, []string{dispatchBinary}, child))
		}
	}
	return 0
}
