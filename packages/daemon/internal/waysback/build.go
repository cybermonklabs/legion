package waysback

import "context"

// BuildManifest reads target's manifest from the git repository at repository.
func BuildManifest(ctx context.Context, repository, target string) (Manifest, error) {
	return buildManifest(ctx, repository, target, Features)
}

func buildManifest(ctx context.Context, repository, target string, features []Feature) (Manifest, error) {
	return Manifest{}, nil
}
