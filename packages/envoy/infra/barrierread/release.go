package barrierread

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
)

// NewRelease is the Release the commands read: the registry through `docker buildx imagetools
// inspect` and GitHub through `gh api`, with the calls and formats of daemon-release-gate.sh's
// read_pin and compare_revision. It needs a registry read of the auth image and a GitHub token
// that reads cybermonklabs/legion.
func NewRelease() Release {
	return toolRelease{run: runTool}
}

// toolRelease runs each read as a command, through run.
type toolRelease struct {
	run func(ctx context.Context, name string, args ...string) ([]byte, error)
}

// runTool runs name with args and returns its stdout, or an error carrying its stderr's first line.
func runTool(ctx context.Context, name string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		line, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		return nil, fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, line)
	}
	return stdout.Bytes(), nil
}

// The formats read_pin reads an image with: its manifest's media type; an index's platforms, each
// os/architecture[/variant] and a space; and the labels of the image of one platform of an index,
// or of a single image.
const (
	mediaTypeFormat   = "{{json .Manifest.MediaType}}"
	platformsFormat   = "{{range .Manifest.Manifests}}{{.Platform.OS}}/{{.Platform.Architecture}}{{if .Platform.Variant}}/{{.Platform.Variant}}{{end}} {{end}}"
	imageLabelsFormat = "{{json .Image.Config.Labels}}"
)

// platformLabelsFormat is the format of the labels of an index's image for platform.
func platformLabelsFormat(platform string) string {
	return `{{json (index .Image "` + platform + `").Config.Labels}}`
}

// platformName is a platform as the platforms format prints one, which the labels format then
// holds inside a template.
var platformName = regexp.MustCompile(`^[a-z0-9._-]+/[a-z0-9._-]+(/[a-z0-9._-]+)?$`)

// imageRevisionLabel is the label of the commit an image was built from.
const imageRevisionLabel = "org.opencontainers.image.revision"

func (r toolRelease) inspect(ctx context.Context, image, format string) ([]byte, error) {
	return r.run(ctx, "docker", "buildx", "imagetools", "inspect", image, "--format", format)
}

// Revisions reads a single image's revision label, or, for an image index, which holds no image
// config of its own, each platform's but the unknown/unknown attestations.
func (r toolRelease) Revisions(ctx context.Context, imageID string) ([]string, error) {
	answer, err := r.inspect(ctx, imageID, mediaTypeFormat)
	if err != nil {
		return nil, err
	}
	var mediaType string
	if err := json.Unmarshal(answer, &mediaType); err != nil {
		return nil, fmt.Errorf("the media type of %s is no JSON string: %w", imageID, err)
	}
	switch {
	case strings.Contains(mediaType, "image.index"), strings.Contains(mediaType, "manifest.list"):
		answer, err := r.inspect(ctx, imageID, platformsFormat)
		if err != nil {
			return nil, err
		}
		var revisions []string
		for _, platform := range strings.Fields(string(answer)) {
			if platform == "unknown/unknown" {
				continue
			}
			if !platformName.MatchString(platform) {
				return nil, fmt.Errorf("the index %s names the platform %q, which is no os/architecture", imageID, platform)
			}
			revision, err := r.revision(ctx, imageID, platformLabelsFormat(platform))
			if err != nil {
				return nil, err
			}
			revisions = append(revisions, revision)
		}
		if len(revisions) == 0 {
			return nil, fmt.Errorf("the index %s names no platform but unknown/unknown", imageID)
		}
		return revisions, nil
	case strings.Contains(mediaType, "image.manifest"), strings.Contains(mediaType, "distribution.manifest.v2"):
		revision, err := r.revision(ctx, imageID, imageLabelsFormat)
		if err != nil {
			return nil, err
		}
		return []string{revision}, nil
	}
	return nil, fmt.Errorf("%s has the media type %q, which is neither an image nor an index", imageID, mediaType)
}

// revision is the revision label of the labels format reads, "" when it names none.
func (r toolRelease) revision(ctx context.Context, imageID, format string) (string, error) {
	answer, err := r.inspect(ctx, imageID, format)
	if err != nil {
		return "", err
	}
	var labels map[string]string
	if err := json.Unmarshal(answer, &labels); err != nil {
		return "", fmt.Errorf("the labels of %s are no JSON object: %w", imageID, err)
	}
	return labels[imageRevisionLabel], nil
}

// Compare is GitHub's comparison of base...head: ahead and identical only with nothing of base
// missing from head.
func (r toolRelease) Compare(ctx context.Context, base, head string) (CompareStatus, error) {
	answer, err := r.run(ctx, "gh", "api", "repos/cybermonklabs/legion/compare/"+base+"..."+head, "--jq", "{status,behind_by}")
	if err != nil {
		return "", err
	}
	var compared struct {
		Status   string `json:"status"`
		BehindBy *int   `json:"behind_by"`
	}
	if err := json.Unmarshal(answer, &compared); err != nil || compared.BehindBy == nil {
		return "", fmt.Errorf("GitHub's comparison of %s...%s reads %q, which holds no status and behind_by", base, head, answer)
	}
	switch status := CompareStatus(compared.Status); status {
	case Ahead, Identical:
		if *compared.BehindBy != 0 {
			return "", fmt.Errorf("GitHub compared %s...%s as %s, behind by %d", base, head, status, *compared.BehindBy)
		}
		return status, nil
	case Behind, Diverged:
		return status, nil
	}
	return "", fmt.Errorf("GitHub compared %s...%s as %q", base, head, compared.Status)
}

// TagCommit is the commit GitHub resolves the tag to.
func (r toolRelease) TagCommit(ctx context.Context, tag string) (string, error) {
	answer, err := r.run(ctx, "gh", "api", "repos/cybermonklabs/legion/commits/refs/tags/"+tag, "--jq", ".sha")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(answer)), nil
}
