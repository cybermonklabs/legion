package ghconfig

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/yamlerr"
)

const HostsFile = "hosts.yml"

const ConfigFile = "config.yml"

const GitUser = "x-access-token"

const Config = "version: \"1\"\n"

type host struct {
	OAuthToken  string          `yaml:"oauth_token"`
	User        string          `yaml:"user"`
	GitProtocol string          `yaml:"git_protocol"`
	Users       map[string]user `yaml:"users,omitempty"`
}

type user struct {
	OAuthToken string `yaml:"oauth_token"`
}

type hostsFile struct {
	GitHub host `yaml:"github.com"`
}

func Hosts(token string) string {
	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(4)
	if err := encoder.Encode(hostsFile{GitHub: host{
		OAuthToken:  token,
		User:        GitUser,
		GitProtocol: "https",
		Users:       map[string]user{GitUser: {OAuthToken: token}},
	}}); err != nil {
		panic(fmt.Sprintf("render %s: %v", HostsFile, err))
	}
	return buf.String()
}

func TokenFromHosts(data []byte) (string, error) {
	var hosts hostsFile
	if err := yaml.Unmarshal(data, &hosts); err != nil {
		return "", fmt.Errorf("parse %s: %s", HostsFile, yamlerr.Reason(err))
	}
	if hosts.GitHub.OAuthToken == "" {
		return "", fmt.Errorf("%s names no github.com oauth_token", HostsFile)
	}
	return hosts.GitHub.OAuthToken, nil
}

func DirToken(dir string) (string, error) {
	hosts, err := ReadRegular(filepath.Join(dir, HostsFile))
	if err != nil {
		return "", err
	}
	token, err := TokenFromHosts(hosts)
	if err != nil {
		return "", fmt.Errorf("%s: %w", dir, err)
	}
	return token, nil
}

type Rendered struct {
	Hosts     string
	Config    string
	App       string
	ExpiresAt time.Time
}

func Render(token, app string, expiresAt time.Time) Rendered {
	return Rendered{Hosts: Hosts(token), Config: Config, App: app, ExpiresAt: expiresAt}
}

// GitPushCredentialEnv carries the destination branch to the credential helper for one Git push.
const GitPushCredentialEnv = "LEGION_GIT_PUSH_CREDENTIAL"

const branchPreparationPrefix = "# legion-branch-preparation "

// BranchCredential holds the alternate credential for the task branch that the worker prepares.
type BranchCredential struct {
	Repository string `json:"repository"`
	Branch     string `json:"branch"`
	Token      string `json:"token"`
}

// WithBranchCredential adds Legion's credential metadata without changing the token that gh reads.
func (r Rendered) WithBranchCredential(credential BranchCredential) Rendered {
	data, err := json.Marshal(credential)
	if err != nil {
		panic(err)
	}
	r.Hosts += branchPreparationPrefix + string(data) + "\n"
	return r
}

// BranchCredentialIn reads the optional branch-preparation credential from hosts.yml.
func BranchCredentialIn(dir string) BranchCredential {
	if dir == "" {
		return BranchCredential{}
	}
	data, err := ReadRegular(filepath.Join(dir, HostsFile))
	if err != nil {
		return BranchCredential{}
	}
	data = bytes.TrimSuffix(data, []byte("\n"))
	data, ok := bytes.CutPrefix(data[bytes.LastIndexByte(data, '\n')+1:], []byte(branchPreparationPrefix))
	var credential BranchCredential
	if !ok || json.Unmarshal(data, &credential) != nil {
		return BranchCredential{}
	}
	return credential
}

const installationPrefix = "# legion-installation "

func RenderInstallation(token, app string, expiresAt time.Time, installation string) Rendered {
	rendered := Render(token, app, expiresAt)
	if token != "" && validInstallationID(installation) {
		rendered.Hosts = fmt.Sprintf("%s%s %x\n", installationPrefix, installation, sha256.Sum256([]byte(token))) + rendered.Hosts
	}
	return rendered
}

func DirInstallation(dir string) (token, installation string) {
	hosts, err := ReadRegular(filepath.Join(dir, HostsFile))
	if err != nil {
		return "", ""
	}
	line, _, _ := bytes.Cut(hosts, []byte{'\n'})
	meta, found := strings.CutPrefix(string(line), installationPrefix)
	if !found {
		return "", ""
	}
	id, fingerprint, _ := strings.Cut(meta, " ")
	if !validInstallationID(id) || len(fingerprint) != sha256.Size*2 {
		return "", ""
	}
	token, err = TokenFromHosts(hosts)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256([]byte(token))) != fingerprint {
		return "", ""
	}
	return token, id
}

func validInstallationID(id string) bool {
	if id == "" || id[0] < '1' || id[0] > '9' {
		return false
	}
	_, err := strconv.ParseUint(id, 10, 64)
	return err == nil
}

func Write(dir string, rendered Rendered, modes paneuser.Modes) (changed bool, err error) {
	if err := modes.MakeDir(dir, modes.Dir()); err != nil {
		return false, err
	}
	if _, err := replaceFile(filepath.Join(dir, ConfigFile), rendered.Config, modes); err != nil {
		return false, err
	}
	return replaceFile(filepath.Join(dir, HostsFile), rendered.Hosts, modes)
}

const MaxFileBytes = 1 << 20

var ErrNotRegular = errors.New("is no regular file")

var ErrTooLarge = fmt.Errorf("is larger than %d bytes, which no file the daemon writes is", MaxFileBytes)

func ReadRegular(path string) ([]byte, error) { return readRegular(path, syscall.O_NOFOLLOW) }

func readRegularFollowing(path string) ([]byte, error) { return readRegular(path, 0) }

func readRegular(path string, follow int) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK|follow, 0)
	if err != nil {
		var errno syscall.Errno
		if errors.As(err, &errno) && (errno == syscall.ELOOP || errno == syscall.ENXIO || errno == syscall.EOPNOTSUPP || errno == syscall.ENODEV) {
			return nil, fmt.Errorf("%s %w", path, ErrNotRegular)
		}
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s %w", path, ErrNotRegular)
	}
	if info.Size() > MaxFileBytes {
		return nil, fmt.Errorf("%s %w", path, ErrTooLarge)
	}
	data, err := io.ReadAll(io.LimitReader(file, MaxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxFileBytes {
		return nil, fmt.Errorf("%s %w", path, ErrTooLarge)
	}
	return data, nil
}

func replaceFile(path, content string, modes paneuser.Modes) (changed bool, err error) {
	current, err := ReadRegular(path)
	switch {
	case err == nil:
		if bytes.Equal(current, []byte(content)) {
			return false, nil
		}
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, ErrTooLarge):
	case errors.Is(err, ErrNotRegular):
		parent, err := filepath.EvalSymlinks(filepath.Dir(path))
		if err != nil {
			return false, err
		}
		if err := rolefile.RemoveTree(filepath.Join(parent, filepath.Base(path))); err != nil {
			return false, err
		}
	default:
		return false, err
	}
	if err := modes.WriteFile(path, modes.File(), content); err != nil {
		return false, err
	}
	return true, nil
}
