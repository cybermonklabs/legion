package core

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type headProofOrigin uint8

const (
	headProofAttributed headProofOrigin = iota
	headProofDirectMerge
	headProofLinkedMerge
)

type headProofScope struct {
	issue, repo string
	origin      headProofOrigin
}

type headProof struct {
	scope        headProofScope
	repo, commit string
	number       int
}

func headProofKey(scope headProofScope, repo, commit string, number int) headProof {
	return headProof{scope: scope, repo: strings.ToLower(repo), commit: commit, number: number}
}

func (c *ComparisonReader) rememberHeadProof(scope headProofScope, repo, commit string, number int, proven bool) {
	if proven && c.storedPredicates != nil {
		c.headProofs[headProofKey(scope, repo, commit, number)] = struct{}{}
	}
}

type basisKey struct {
	repo   string
	commit string
	number int
}

func basisKeyOf(repo string, basis model.CheckBasis) (basisKey, bool) {
	if basis.PullRequest == nil {
		return basisKey{}, false
	}
	if basis.HeadRepo != "" {
		repo = basis.Repo
	}
	return basisKey{repo: strings.ToLower(repo), commit: basis.Commit, number: *basis.PullRequest}, true
}

func (c comparison) unprovenAt(repo string, basis model.CheckBasis) string {
	key, named := basisKeyOf(repo, basis)
	if !named {
		return ""
	}
	cause, held := c.unproven[key]
	if !held {
		return ""
	}
	return cmp.Or(reasonOf([]readCause{cause}), model.ReasonReadFailed)
}

func (c comparison) unprovenRead(repo string, basis model.CheckBasis) readCause {
	key, _ := basisKeyOf(repo, basis)
	return c.unproven[key]
}

func (c comparison) unprovenNonSubject(repo string, basis model.CheckBasis) bool {
	key, named := basisKeyOf(repo, basis)
	if _, unproven := c.unproven[key]; !named || !unproven {
		return false
	}
	return !slices.ContainsFunc(c.subjects, func(subject headSubject) bool {
		subjectKey, named := basisKeyOf(subject.repo, subject.basis)
		return named && subjectKey == key
	})
}

func (c *ComparisonReader) unprovenBases(heads []delivery.AttributedHead) map[basisKey]readCause {
	if !c.needsProvenAttribution() {
		return nil
	}
	var unproven map[basisKey]readCause
	for _, head := range heads {
		if head.Proven {
			continue
		}
		if unproven == nil {
			unproven = map[basisKey]readCause{}
		}
		unproven[basisKey{repo: strings.ToLower(head.RowRepo()), commit: head.HeadSHA, number: head.Number}] =
			c.unprovenCause(head.RowRepo(), head.Number, head.Incomplete, head.Refused)
	}
	return unproven
}

func (c *ComparisonReader) unprovenCause(repo string, number int, stamp delivery.EarlierRead, refused bool) readCause {
	if refused {
		return readCause{key: causeKey{dependency: dependencyPull, repo: repo, number: number}, err: earlierReadErr(errRefused, stamp)}
	}
	return *c.pullCause(causeKey{dependency: dependencyHistory, repo: repo, number: number}, repo, number, stamp, errStillUnproven)
}

func (c *ComparisonReader) unprovenCIHeads(ctx context.Context, issueKey string) map[ciHeadKey][]delivery.AttributedHead {
	if !c.needsProvenAttribution() {
		return nil
	}
	heads, err := c.attributedHeads(ctx, issueKey)
	if err != nil {
		return nil
	}
	unproven := map[ciHeadKey][]delivery.AttributedHead{}
	for _, head := range heads {
		if !head.Proven {
			key := ciHeadKeyOf(head.Repo, head.HeadSHA)
			unproven[key] = append(unproven[key], head)
		}
	}
	for _, head := range heads {
		if head.Proven {
			delete(unproven, ciHeadKeyOf(head.Repo, head.HeadSHA))
		}
	}
	return unproven
}

func (c *ComparisonReader) needsProvenAttribution() bool {
	return c.at == NoCommitNamed && (c.closeDiscovery == nil || c.storedPredicates != nil)
}
