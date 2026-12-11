// Package imageoutput transfers native test images as archives rather than Docker daemon state.
package imageoutput

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"

	"github.com/sjawhar/envoy/testcheckout"
)

// Identity binds the BuildKit base manifest and the Docker image configuration to one archive.
type Identity struct {
	Manifest string `json:"manifest"`
	Config   string `json:"config"`
}

func digestOK(s string) bool {
	if !strings.HasPrefix(s, "sha256:") || len(s) != 71 {
		return false
	}
	for _, c := range s[7:] {
		if !strings.ContainsRune("0123456789abcdef", c) {
			return false
		}
	}
	return true
}

func readIdentity(path string) (Identity, error) {
	var id Identity
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &id)
	}
	if err != nil {
		return id, fmt.Errorf("read image identity %s: %w", path, err)
	}
	if !digestOK(id.Manifest) || !digestOK(id.Config) {
		return id, fmt.Errorf("%s must name one sha256 manifest and configuration", path)
	}
	return id, nil
}

// tarMember reads a small metadata member, never a layer, from a BuildKit archive.
func tarMember(archive, name string) ([]byte, error) {
	f, err := os.Open(archive)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("%s has no %s", archive, name)
		}
		if err != nil {
			return nil, err
		}
		if path.Clean(h.Name) != name {
			continue
		}
		if h.Typeflag != tar.TypeReg || h.Size > 1<<20 {
			return nil, fmt.Errorf("%s: %s is not a metadata file of at most 1 MiB", archive, name)
		}
		return io.ReadAll(tr)
	}
}

func archiveIdentity(archive string) (Identity, error) {
	layout, err := tarMember(archive, "oci-layout")
	if err != nil {
		return Identity{}, err
	}
	var version struct{ ImageLayoutVersion string }
	if err := json.Unmarshal(layout, &version); err != nil || version.ImageLayoutVersion != "1.0.0" {
		return Identity{}, errors.New("archive must contain OCI layout version 1.0.0")
	}
	var index struct {
		Manifests []struct{ Digest string }
	}
	b, err := tarMember(archive, "index.json")
	if err != nil {
		return Identity{}, err
	}
	if err := json.Unmarshal(b, &index); err != nil {
		return Identity{}, fmt.Errorf("decode archive index: %w", err)
	}
	if len(index.Manifests) != 1 || !digestOK(index.Manifests[0].Digest) {
		return Identity{}, errors.New("archive index must name exactly one sha256 manifest")
	}
	id := Identity{Manifest: index.Manifests[0].Digest}
	b, err = tarMember(archive, "blobs/sha256/"+id.Manifest[7:])
	if err != nil {
		return id, err
	}
	if got := fmt.Sprintf("sha256:%x", sha256.Sum256(b)); got != id.Manifest {
		return id, fmt.Errorf("archive manifest hashes to %s, not %s", got, id.Manifest)
	}
	var doc struct {
		Config    struct{ Digest string }
		Manifests []struct{ Digest string }
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		return id, fmt.Errorf("decode image manifest: %w", err)
	}
	switch {
	case digestOK(doc.Config.Digest):
		id.Config = doc.Config.Digest
	case len(doc.Manifests) == 1 && digestOK(doc.Manifests[0].Digest):
		nested := doc.Manifests[0].Digest
		b, err = tarMember(archive, "blobs/sha256/"+nested[7:])
		if err != nil {
			return id, err
		}
		if got := fmt.Sprintf("sha256:%x", sha256.Sum256(b)); got != nested {
			return id, fmt.Errorf("archive nested manifest hashes to %s, not %s", got, nested)
		}
		var inner struct{ Config struct{ Digest string } }
		if err := json.Unmarshal(b, &inner); err != nil {
			return id, fmt.Errorf("decode nested image manifest: %w", err)
		}
		id.Config = inner.Config.Digest
	}
	if !digestOK(id.Config) {
		return id, errors.New("archive manifest must name one sha256 configuration")
	}
	b, err = tarMember(archive, "blobs/sha256/"+id.Config[7:])
	if err != nil {
		return id, err
	}
	if got := fmt.Sprintf("sha256:%x", sha256.Sum256(b)); got != id.Config {
		return id, fmt.Errorf("archive configuration hashes to %s, not %s", got, id.Config)
	}
	// The Docker exporter includes manifest.json beside the OCI layout. Docker loads the
	// configuration it names; BuildKit consumes the manifest from index.json.
	b, err = tarMember(archive, "manifest.json")
	if err != nil {
		return id, err
	}
	var docker []struct {
		Config   string
		RepoTags []string
	}
	if err := json.Unmarshal(b, &docker); err != nil {
		return id, fmt.Errorf("decode Docker archive manifest: %w", err)
	}
	configHex := id.Config[7:]
	configMatches := len(docker) == 1 && (docker[0].Config == "blobs/sha256/"+configHex || docker[0].Config == configHex+".json")
	if !configMatches || len(docker[0].RepoTags) != 0 {
		return id, errors.New("Docker archive must name the same configuration and no mutable tag")
	}
	return id, nil
}

// Verify checks that the archive's single manifest and Docker configuration match its identity.
func Verify(archive, identity string) (Identity, error) {
	want, err := readIdentity(identity)
	if err != nil {
		return want, err
	}
	got, err := archiveIdentity(archive)
	if err != nil {
		return got, err
	}
	if got != want {
		return got, fmt.Errorf("archive identity %+v does not match %s: %+v", got, identity, want)
	}
	return got, nil
}

// FromEnv loads a Bazel-declared archive on this consumer's runner. Non-Bazel callers retain
// their explicitly supplied, already-built image. Neither route builds an image.
func FromEnv(name string) (string, error) {
	output := os.Getenv(name + "_OUTPUT")
	if output == "" {
		if image := os.Getenv(name); image != "" {
			return image, nil
		}
		return "", fmt.Errorf("%s is unset; supply an already-built image or run the configured Bazel test", name)
	}
	output = testcheckout.Runfile(output)
	id, err := readIdentity(output + ".identity.json")
	if err != nil {
		return "", err
	}
	var loadOut bytes.Buffer
	if err := command(io.MultiWriter(os.Stderr, &loadOut), os.Stderr, "image", "load", "--input", output+".tar"); err != nil {
		return "", err
	}
	tagSource := id.Config
	for line := range strings.SplitSeq(loadOut.String(), "\n") {
		loaded, ok := strings.CutPrefix(strings.TrimSpace(line), "Loaded image ID:")
		if !ok {
			continue
		}
		loaded = strings.TrimSpace(loaded)
		if loaded != id.Config && loaded != id.Manifest {
			return "", fmt.Errorf("docker image load reported %s, expected %s or %s", loaded, id.Config, id.Manifest)
		}
		tagSource = loaded
	}
	// Pulumi's RemoteImage resolves a local repository name. Its full config digest is the
	// name, so unrelated builds never share a mutable CI tag. Tagging by the verified loaded
	// ID supports both the classic Docker store (config digest) and containerd store (manifest digest).
	ref := "legion-native-image:sha256-" + id.Config[7:]
	if err := command(nil, os.Stderr, "image", "tag", tagSource, ref); err != nil {
		return "", err
	}
	return ref, nil
}

func command(stdout, stderr io.Writer, args ...string) error {
	cmd := exec.Command("docker", args...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker %s: %w", strings.Join(args, " "), err)
	}
	return nil
}

// BuildOptions are the declared inputs and outputs of an image_archive_test action.
type BuildOptions struct {
	Root, File, Archive, Identity, BuildkitWorkflow string
	BaseArchive, BaseIdentity                       string
}

// Build exports the original Dockerfile once. The Docker exporter writes both a loadable
// manifest.json and an OCI layout, which a downstream BuildKit consumes after extraction.
func Build(o BuildOptions) (err error) {
	for _, p := range []*string{&o.Root, &o.Archive, &o.Identity, &o.BuildkitWorkflow, &o.BaseArchive, &o.BaseIdentity} {
		if *p != "" {
			*p, err = filepath.Abs(*p)
			if err != nil {
				return err
			}
		}
	}
	root, err := filepath.EvalSymlinks(o.Root)
	if err != nil {
		return err
	}
	workflow, err := os.ReadFile(o.BuildkitWorkflow)
	if err != nil {
		return err
	}
	var images []string
	for line := range strings.SplitSeq(string(workflow), "\n") {
		if image, ok := strings.CutPrefix(strings.TrimSpace(line), "image="); ok {
			images = append(images, image)
		}
	}
	if len(images) != 1 {
		return errors.New("BuildKit workflow must declare one digest-pinned builder image")
	}
	if _, digest, ok := strings.Cut(images[0], "@"); !ok || !digestOK(digest) {
		return errors.New("BuildKit workflow must declare one digest-pinned builder image")
	}
	scratch, err := os.MkdirTemp("", "native-image-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(scratch)) }()
	key := sha256.Sum256([]byte(scratch))
	builder := "native-image-" + hex.EncodeToString(key[:10])
	// Buildx state belongs to this action, not to another action's selected builder.
	env := append(os.Environ(), "BUILDX_CONFIG="+filepath.Join(scratch, "buildx"), "BUILDX_METADATA_PROVENANCE=disabled", "DOCKER_BUILD_SUMMARY=false")
	if os.Getenv("HOME") == "" {
		env = append(env, "HOME="+scratch)
	}
	run := func(args ...string) error {
		cmd := exec.Command("docker", args...)
		cmd.Dir, cmd.Env = filepath.Dir(root), env
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("docker %s: %w", strings.Join(args, " "), err)
		}
		return nil
	}
	if err := run("buildx", "create", "--name", builder, "--driver", "docker-container", "--driver-opt", "provenance-add-gha=false", "--driver-opt", "image="+images[0]); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, run("buildx", "rm", builder)) }()
	args := []string{"buildx", "build", "--builder", builder, "--file", o.File, "--platform", "linux/amd64", "--provenance=false", "--output", "type=docker,dest=" + o.Archive}
	if o.BaseArchive != "" {
		id, err := Verify(o.BaseArchive, o.BaseIdentity)
		if err != nil {
			return err
		}
		layout := filepath.Join(scratch, "base")
		if err := extractLayout(o.BaseArchive, layout); err != nil {
			return err
		}
		args = append(args, "--build-context", "smoke_base=oci-layout://"+layout+"@"+id.Manifest, "--build-arg", "BASE=smoke_base")
	}
	if err := run(append(args, ".")...); err != nil {
		return err
	}
	id, err := archiveIdentity(o.Archive)
	if err != nil {
		return err
	}
	b, err := json.Marshal(id)
	if err != nil {
		return err
	}
	return os.WriteFile(o.Identity, append(b, '\n'), 0o644)
}

func extractLayout(archive, dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	f, err := os.Open(archive)
	if err != nil {
		return err
	}
	defer f.Close()
	tr := tar.NewReader(f)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		clean := path.Clean(h.Name)
		if clean == "" || strings.HasPrefix(clean, "/") || clean == ".." || strings.HasPrefix(clean, "../") {
			return fmt.Errorf("image archive contains invalid entry path %q", h.Name)
		}
		switch h.Typeflag {
		case tar.TypeDir:
			if clean == "." {
				continue
			}
			if err := root.MkdirAll(clean, 0o755); err != nil {
				return err
			}
		case tar.TypeReg:
			if parent := path.Dir(clean); parent != "." {
				if err := root.MkdirAll(parent, 0o755); err != nil {
					return err
				}
			}
			out, err := root.OpenFile(clean, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
			if err != nil {
				return err
			}
			_, copyErr := io.Copy(out, tr)
			if err := errors.Join(copyErr, out.Close()); err != nil {
				return err
			}
		default:
			return fmt.Errorf("image archive contains unsupported entry %q of type %d", h.Name, h.Typeflag)
		}
	}
}
