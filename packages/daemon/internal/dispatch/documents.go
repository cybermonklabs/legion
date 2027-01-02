package dispatch

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/documents"
)

const artifactsPath = "/api/v2/artifacts"

func (c *HTTPClient) Artifacts(ctx context.Context, key string) ([]Artifact, error) {
	return followList[Artifact](ctx, c, artifactsPath, url.Values{"issue": {key}, "limit": {strconv.Itoa(listPageLimit)}})
}

// ArtifactAt answers the document or file that an issue holds under a slug, or nil where it holds none. The
// text of a document comes only where text is true.
func (c *HTTPClient) ArtifactAt(ctx context.Context, key, slug string, text bool) (*Artifact, error) {
	query := url.Values{"issue": {key}, "slug": {slug}}
	if text {
		query.Set("include", "text")
	}
	artifacts, err := followList[Artifact](ctx, c, artifactsPath, query)
	if err != nil {
		return nil, err
	}
	at := slices.IndexFunc(artifacts, func(artifact Artifact) bool { return artifact.Slug == slug && !artifact.Retired })
	if at < 0 {
		return nil, nil
	}
	return &artifacts[at], nil
}

func (c *HTTPClient) UploadArtifact(ctx context.Context, key, name, content, idempotencyKey string) (string, error) {
	var response struct {
		Artifact struct {
			Slug string `json:"slug"`
		} `json:"artifact"`
	}
	if err := c.requestKeyed(ctx, http.MethodPost, artifactsPath+"?"+url.Values{"issue": {key}}.Encode(), idempotencyKey, struct {
		documents.ArtifactUpload
		Actor actor `json:"actor"`
	}{documents.ArtifactUpload{Name: name, Content: &content}, c.actor(key)}, &response); err != nil {
		return "", err
	}
	if response.Artifact.Slug == "" {
		return "", fmt.Errorf("upload Dispatch document %s of %s: the answer names no slug", name, key)
	}
	return response.Artifact.Slug, nil
}

func (c *HTTPClient) VersionBlocks(ctx context.Context, artifactID string, version int) ([]DocumentBlock, error) {
	path := ArtifactPath(artifactID) + "/versions/" + strconv.Itoa(version) + "?include=blocks"
	if version < 1 {
		return nil, noSuchVersion(path, artifactID, version)
	}
	var response versionBlocksResponse
	if err := c.request(ctx, http.MethodGet, path, nil, &response); err != nil {
		return nil, err
	}
	if response.Blocks == nil {
		return nil, ErrNoBlocks
	}
	if response.Number != version {
		return nil, otherVersion(path, artifactID, version, response.Number)
	}
	return documentBlocks(path, artifactID, version, response.Markdown, *response.Blocks)
}

// PlanDocument reads the text, the blocks and the task identities of one version from one answer, so that no
// part of them is of another version.
func (c *HTTPClient) PlanDocument(ctx context.Context, artifactID string, version int) (DocumentVersion, error) {
	path := ArtifactPath(artifactID) + "?include=text,blocks,task_identities&version=" + strconv.Itoa(version)
	if version < 1 {
		return DocumentVersion{}, noSuchVersion(path, artifactID, version)
	}
	var response planVersionResponse
	if err := c.request(ctx, http.MethodGet, path, nil, &response); err != nil {
		return DocumentVersion{}, err
	}
	switch {
	case response.SelectedVersion.Number != version:
		return DocumentVersion{}, otherVersion(path, artifactID, version, response.SelectedVersion.Number)
	case response.Markdown == nil:
		return DocumentVersion{}, fmt.Errorf("read Dispatch document %s at version %d: %w", artifactID, version, ErrStoredFile)
	case response.Blocks == nil:
		return DocumentVersion{}, ErrNoBlocks
	}
	blocks, err := documentBlocks(path, artifactID, version, *response.Markdown, *response.Blocks)
	if err != nil {
		return DocumentVersion{}, err
	}
	return DocumentVersion{ArtifactID: artifactID, IssueKey: deref(response.IssueKey), Version: version, Blocks: blocks}, nil
}

func noSuchVersion(path, artifactID string, version int) error {
	return failedRead(path, "no request was sent because a document version must be positive",
		fmt.Errorf("read Dispatch document %s at version %d: a version is 1 or more", artifactID, version))
}

func otherVersion(path, artifactID string, version, answered int) error {
	cause := fmt.Sprintf("Dispatch answered version %d", answered)
	return failedRead(path, cause, fmt.Errorf("read Dispatch document %s at version %d: %s", artifactID, version, cause))
}

func documentBlocks(path, artifactID string, version int, markdown string, answered []versionBlockAnswer) ([]DocumentBlock, error) {
	blocks := make([]DocumentBlock, 0, len(answered))
	for _, block := range answered {
		if block.From < 0 || block.To < block.From || block.To > len(markdown) {
			return nil, failedRead(path, "a block's byte range is outside the returned Markdown",
				fmt.Errorf("read Dispatch document %s at version %d: block %s spans %d to %d of %d bytes", artifactID, version, block.ID, block.From, block.To, len(markdown)))
		}
		rendering := markdown[block.From:block.To]
		_, rest, opened := strings.Cut(rendering, "\n")
		closing := strings.LastIndexByte(rest, '\n')
		if !opened || closing < 0 {
			return nil, failedRead(path, "the returned Markdown does not fence a block",
				fmt.Errorf("read Dispatch document %s at version %d: block %s is %q, not a fenced block", artifactID, version, block.ID, rendering))
		}
		attributes := make(map[string]string, len(block.Attributes))
		for _, attribute := range block.Attributes {
			attributes[attribute.Name] = string(attribute.Value)
		}
		blocks = append(blocks, DocumentBlock{ID: block.ID, BlockID: block.BlockID, Type: block.Type, Attributes: attributes, Text: rest[:closing]})
	}
	return blocks, nil
}
