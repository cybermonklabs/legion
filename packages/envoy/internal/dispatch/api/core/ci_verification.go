package core

import (
	"context"
	"errors"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

type CIStamp struct {
	VerifiedRev    uint64
	VerifiedStream int64
}

type CIStamps interface {
	Stamp(ctx context.Context, owner, repo, number, sha string) (CIStamp, bool, error)
}

// CIVerification is a CIStamp as an answer gives it, in exact base-10 strings.
type CIVerification struct {
	VerifiedRev    string `json:"verified_rev"`
	VerifiedStream string `json:"verified_stream"`
}

// ReadCIVerification reads the stamps of the head sha of a pull request from the CI record of repository. It
// finds none where repository is not issueRepository, which is the repository of the issue that the caller
// reads, or where the record holds no such head.
func ReadCIVerification(ctx context.Context, records CIStamps, issueRepository *string, repository string, number int64, sha string) (CIVerification, bool, error) {
	if issueRepository == nil || !strings.EqualFold(*issueRepository, repository) {
		return CIVerification{}, false, nil
	}
	if records == nil {
		return CIVerification{}, false, errors.New("the CI record reader is unavailable")
	}
	owner, repo, err := refs.SplitGitHubRepo(repository)
	if err != nil {
		return CIVerification{}, false, err
	}
	stamp, found, err := records.Stamp(ctx, owner, repo, strconv.FormatInt(number, 10), sha)
	if err != nil || !found {
		return CIVerification{}, false, err
	}
	return CIVerification{
		VerifiedRev: strconv.FormatUint(stamp.VerifiedRev, 10), VerifiedStream: strconv.FormatInt(stamp.VerifiedStream, 10),
	}, true, nil
}
