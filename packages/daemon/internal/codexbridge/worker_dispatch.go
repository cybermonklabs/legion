package codexbridge

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	workerProofEnv     = "LEGION_CODEX_DISPATCH_PROOF"
	workerQuestion     = "tools.experimental_request_user_input.enabled"
	workerMessageTool  = "send_message_to_user_async"
	workerMessage      = "features." + workerMessageTool
	workerCatalog      = "model_catalog_json"
	workerSQLiteHome   = "sqlite_home"
	workerSessionFlags = "sessionFlags"
	workerCatalogLimit = 16 << 20
)

type workerDispatchPolicy struct {
	proof, catalog string
	digest         [sha256.Size]byte
	generation     uint64
	peer           workerProcess
}

type workerProcess struct {
	PID    int    `json:"pid"`
	Start  string `json:"start"`
	Device string `json:"device"`
	Inode  string `json:"inode"`
}

func prepareWorkerDispatch(cfg Config) (*workerDispatchPolicy, error) {
	home := shimwire.EnvValue(cfg.Env, "CODEX_HOME")
	generation := launchGeneration(shimwire.EnvValue(cfg.Env, "LEGION_GENERATION"))
	if generation == 0 || generation >= 1<<53 || !filepath.IsAbs(home) ||
		cfg.ThreadFile != filepath.Join(home, fmt.Sprintf("thread-%d.json", generation)) ||
		shimwire.EnvValue(cfg.Env, "LEGION_CODEX_THREAD_FILE") != cfg.ThreadFile {
		return nil, errors.New("the managed Codex app server needs its generation's thread marker and Codex home")
	}
	if canonical, err := filepath.EvalSymlinks(home); err != nil || canonical != home {
		return nil, errors.New("the managed Codex app server needs a canonical Codex home")
	}
	dir := filepath.Join(home, ".legion-dispatch")
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, fmt.Errorf("create the Codex Dispatch proof directory: %w", err)
	}
	return &workerDispatchPolicy{
		proof:      filepath.Join(dir, strconv.FormatUint(generation, 10)+".json"),
		catalog:    filepath.Join(dir, "models.json"),
		generation: generation,
	}, nil
}

func (p *workerDispatchPolicy) loadCatalog(ctx context.Context, cfg Config) error {
	root, err := openWorkerDispatchDir(filepath.Dir(p.catalog))
	if err != nil {
		return err
	}
	defer root.Close()

	debug := exec.CommandContext(ctx, cfg.Argv[0], "debug", "models")
	debug.Dir, debug.Env = cfg.Dir, cfg.Env
	raw, err := debug.Output()
	if err != nil {
		return fmt.Errorf("read the pinned Codex model catalog: %w", err)
	}
	filtered, err := filterWorkerCatalog(raw)
	if err != nil {
		return err
	}
	p.digest = sha256.Sum256(append(filtered, '\n'))
	if err := writeNativeState(root, filepath.Base(p.catalog), json.RawMessage(filtered)); err != nil {
		return fmt.Errorf("write the filtered Codex model catalog: %w", err)
	}
	return p.verifyCatalog(root)
}

func filterWorkerCatalog(raw []byte) ([]byte, error) {
	if len(raw) >= workerCatalogLimit {
		return nil, errors.New("the pinned Codex model catalog exceeds the size limit")
	}
	var catalog map[string]json.RawMessage
	var models []map[string]json.RawMessage
	if err := json.Unmarshal(raw, &catalog); err != nil || json.Unmarshal(catalog["models"], &models) != nil || len(models) == 0 {
		return nil, errors.New("codex debug models returned no model catalog")
	}
	for _, model := range models {
		var tools []json.RawMessage
		if err := json.Unmarshal(model["experimental_supported_tools"], &tools); err != nil || tools == nil {
			return nil, errors.New("codex debug models returned a model without an experimental tool list")
		}
		tools = slices.DeleteFunc(tools, func(tool json.RawMessage) bool {
			var name string
			return json.Unmarshal(tool, &name) == nil && name == workerMessageTool
		})
		encoded, err := json.Marshal(tools)
		if err != nil {
			return nil, err
		}
		model["experimental_supported_tools"] = encoded
	}
	encoded, err := json.Marshal(models)
	if err != nil {
		return nil, err
	}
	catalog["models"] = encoded
	return json.Marshal(catalog)
}

func openWorkerDispatchDir(dir string) (*os.Root, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("inspect the Codex Dispatch proof directory: %w", err)
	}
	if !info.IsDir() || info.Mode().Perm() != 0o700 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errors.New("the Codex Dispatch proof directory must be a worker-owned mode-0700 directory")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		root.Close()
		return nil, errors.New("the Codex Dispatch proof directory changed while opening it")
	}
	return root, nil
}

func (p *workerDispatchPolicy) verifyCatalog(root *os.Root) error {
	file, err := root.OpenFile(filepath.Base(p.catalog), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return fmt.Errorf("open the filtered catalog: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("inspect the filtered catalog: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || info.Size() > workerCatalogLimit ||
		info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errors.New("the filtered catalog must be a worker-owned mode-0600 regular file within the size limit")
	}
	digest := sha256.New()
	size, err := io.Copy(digest, io.LimitReader(file, workerCatalogLimit+1))
	if err != nil || size > workerCatalogLimit || !slices.Equal(digest.Sum(nil), p.digest[:]) {
		return errors.New("the filtered catalog differs from the verified pinned Codex catalog")
	}
	return nil
}

func (p *workerDispatchPolicy) configArgs() []string {
	catalog, _ := json.Marshal(p.catalog)
	return []string{
		"--config", workerQuestion + "=false",
		"--config", workerMessage + "=false",
		"--config", workerCatalog + "=" + string(catalog),
	}
}

func (b *bridge) checkWorkerDispatch(ctx context.Context, p *workerDispatchPolicy, cwd string) error {
	effective, err := b.callStartup(ctx, "config/read", map[string]any{"cwd": cwd, "includeLayers": true})
	if err != nil {
		return err
	}
	managed, err := b.callStartup(ctx, "configRequirements/read", nil)
	if err != nil {
		return err
	}
	var response struct {
		Config  map[string]any            `json:"config"`
		Origins map[string]map[string]any `json:"origins"`
		Layers  []struct {
			Name   map[string]any `json:"name"`
			Config map[string]any `json:"config"`
		} `json:"layers"`
	}
	if err := json.Unmarshal(effective, &response); err != nil || response.Config == nil || response.Origins == nil || response.Layers == nil {
		return errors.New("Codex did not return effective configuration with its origins and layers")
	}
	for _, setting := range []struct {
		key  string
		want any
	}{
		{workerQuestion, false}, {workerMessage, false}, {workerCatalog, p.catalog},
	} {
		origin, _ := workerConfigValue(response.Origins[setting.key], "name.type")
		if origin != workerSessionFlags {
			return fmt.Errorf("Codex %s has no session flag origin", setting.key)
		}
		actual, present := workerConfigValue(response.Config, setting.key)
		if actual != setting.want && (setting.key != workerQuestion || present) {
			return fmt.Errorf("Codex reported an unexpected effective value for %s", setting.key)
		}
		found := false
		for _, layer := range response.Layers {
			value, present := workerConfigValue(layer.Config, setting.key)
			if !present {
				continue
			}
			if layer.Name["type"] != workerSessionFlags {
				return fmt.Errorf("Codex %s is declared in a non-session layer", setting.key)
			}
			if value != setting.want {
				return fmt.Errorf("Codex has a conflicting session flag for %s", setting.key)
			}
			found = true
		}
		if !found {
			return fmt.Errorf("Codex did not report the session flag for %s", setting.key)
		}
	}
	for _, layer := range response.Layers {
		if _, found := workerConfigValue(layer.Config, workerSQLiteHome); found {
			return errors.New("Codex configuration overrides the worker's sqlite_home")
		}
	}
	var requirements map[string]json.RawMessage
	if err := json.Unmarshal(managed, &requirements); err != nil || requirements["requirements"] == nil {
		return errors.New("Codex did not return managed configuration requirements")
	}
	var policy map[string]any
	if err := json.Unmarshal(requirements["requirements"], &policy); err != nil {
		return errors.New("Codex returned malformed managed configuration requirements")
	}
	for _, key := range []string{
		"featureRequirements." + workerMessageTool, "modelCatalogJson", workerCatalog, workerQuestion, "sqliteHome", workerSQLiteHome,
	} {
		if value, _ := workerConfigValue(policy, key); value != nil {
			return fmt.Errorf("Codex managed requirements declare %s", key)
		}
	}
	root, err := openWorkerDispatchDir(filepath.Dir(p.catalog))
	if err != nil {
		return err
	}
	defer root.Close()
	return p.verifyCatalog(root)
}

func workerConfigValue(object map[string]any, key string) (any, bool) {
	if value, found := object[key]; found {
		return value, true
	}
	parent, rest, found := strings.Cut(key, ".")
	if !found {
		return nil, false
	}
	nested, _ := object[parent].(map[string]any)
	return workerConfigValue(nested, rest)
}

func (p *workerDispatchPolicy) publish(threadID string) error {
	root, err := openWorkerDispatchDir(filepath.Dir(p.proof))
	if err != nil {
		return err
	}
	defer root.Close()
	if err := p.verifyCatalog(root); err != nil {
		return err
	}
	if live, err := readWorkerProcess(p.peer.PID); err != nil || live != p.peer {
		return errors.New("the private Codex socket peer's process identity changed before proof publication")
	}
	return writeNativeState(root, filepath.Base(p.proof), struct {
		ThreadID   string `json:"threadId"`
		Generation uint64 `json:"generation"`
		workerProcess
		Catalog string `json:"catalog"`
	}{threadID, p.generation, p.peer, p.catalog})
}
