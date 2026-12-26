package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func issueChildReads(children []model.IssueChild) []displaymodel.IssueChild {
	if children == nil {
		return nil
	}
	reads := make([]displaymodel.IssueChild, len(children))
	for index := range children {
		child := &children[index]
		read := &reads[index]
		*read = displaymodel.IssueChild{
			Key: child.Key, Title: child.Title, Status: child.Status,
			SubtreeDone: child.SubtreeDone, SubtreeTotal: child.SubtreeTotal, ActiveAt: child.ActiveAt,
			ExternalLinks: child.ExternalLinks, Needs: child.Needs, Claim: child.Claim,
		}
		if child.Blockers != nil {
			read.Blockers = make([]displaymodel.IssueBlocker, len(child.Blockers))
			for at := range child.Blockers {
				blocker := &child.Blockers[at]
				read.Blockers[at] = displaymodel.IssueBlocker{Key: blocker.Key, Title: blocker.Title, Status: blocker.Status}
			}
		}
	}
	return reads
}
