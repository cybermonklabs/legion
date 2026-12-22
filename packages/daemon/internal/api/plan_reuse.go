package api

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/commitid"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type readdTaskRead struct {
	refs  []string
	needs []string
}

type readdPlanRead struct {
	issue record.Issue
	tasks []readdTaskRead
	joins map[string]record.TaskRefMerge
}

func (s *server) readReaddedRefs(ctx context.Context, key string, generation uint64, given plan.Plan, held intake.HeldPlan) (map[string]intake.PlanRefRead, error) {
	read, err := store.ReadOnly(ctx, s.pool, "read the earlier work of "+key, func(ctx context.Context, tx pgx.Tx) (readdPlanRead, error) {
		var read readdPlanRead
		stored, err := s.records.Plan(ctx, tx, key, generation)
		if err != nil || stored == nil || !held.Reads(stored.Version) || stored.Version.Version >= given.Version ||
			stored.Version.ArtifactID != "" && stored.Version.ArtifactID != given.ArtifactID {
			return read, err
		}
		var added []string
		for _, task := range given.Tasks {
			if _, found := stored.TaskOf(task.ID); !found {
				added = append(added, task.ID)
			}
		}
		removed, err := record.RemovedPlanTasks(ctx, tx, key, generation, added)
		if err != nil || len(removed) == 0 {
			return read, err
		}
		ids := make([]string, len(given.Tasks))
		for i, task := range given.Tasks {
			ids[i] = task.ID
		}
		choices, err := record.ProposedTaskBranches(ctx, tx, key, generation, stored, ids)
		if err != nil {
			return read, err
		}
		issue, err := s.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return read, err
		}
		read.issue = *issue
		for _, task := range given.Tasks {
			earlier, found := removed[task.ID]
			if !found || earlier.Started || len(earlier.RunSteps) != 0 || len(earlier.PullRequests) != 0 {
				continue
			}
			refs := record.ReaddTaskRefs(choices[task.ID].Ref, len(task.Needs))
			candidate := readdTaskRead{refs: refs, needs: make([]string, 0, len(task.Needs))}
			for _, id := range task.Needs {
				name := choices[id].Ref
				if need, found := stored.TaskOf(id); found {
					switch {
					case stored.TaskAttestations && need.JoinedHead != "":
						name = need.JoinedHead
					case stored.TaskAttestations && need.PassedHead != "":
						name = need.PassedHead
					}
				}
				candidate.needs = append(candidate.needs, name)
			}
			read.tasks = append(read.tasks, candidate)
		}
		if len(read.tasks) > 0 {
			read.joins, err = record.TaskRefMerges(ctx, tx, key)
		}
		return read, err
	})
	if err != nil || len(read.tasks) == 0 {
		return nil, err
	}
	refs := make(map[string]intake.PlanRefRead, len(read.tasks))
	repo, err := read.issue.Repository()
	var github githubrest.Client
	if err == nil && s.tokens != nil {
		repo = s.serving(repo)
		lease, err := s.tokens.ReadToken(ctx, appauth.Implement, repo.Owner())
		if err == nil {
			github = githubrest.Client{Token: lease.Token, API: githubrest.RepositoryAPI(s.githubAPI, repo)}
		}
	}
	for _, task := range read.tasks {
		s.readReaddedTask(ctx, github, repo, read, task, refs)
	}
	return refs, nil
}

func (s *server) readReaddedTask(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, read readdPlanRead, task readdTaskRead, refs map[string]intake.PlanRefRead) {
	for _, ref := range task.refs {
		refs[ref] = intake.PlanRefRead{ReaddedRef: record.ReaddedRef{Unread: true}}
	}
	if github.API == "" {
		return
	}
	pulls, err := github.PullRequestsOn(ctx, repo.Owner(), task.refs[0])
	if err != nil {
		return
	}
	own := refs[task.refs[0]]
	own.Repository = repo.String()
	complete := true
	for _, pull := range pulls {
		switch pull.State {
		case "open":
			own.OpenPulls = append(own.OpenPulls, pull.Number)
		case "closed":
			own.RetiredPulls = append(own.RetiredPulls, pull.Number)
		default:
			complete = false
		}
	}
	refs[task.refs[0]] = own
	if !complete || len(own.OpenPulls) != 0 {
		return
	}
	for _, ref := range task.refs {
		p := refs[ref]
		p.Head, err = ghbranch.Head(ctx, github, repo, ref)
		if ghbranch.NoBranch(err) {
			p.Unread = false
		} else if err != nil || !commitid.Valid(p.Head) {
			continue
		}
		refs[ref] = p
	}
	mergedHeads := ghbranch.TaskMergedHeads(read.issue, pulls)
	var needHeads []string
	var start string
	for _, ref := range task.refs {
		if refs[ref].Head == "" {
			continue
		}
		if start == "" {
			needHeads, start, err = readdedTaskBase(ctx, github, repo, read.issue, task)
			if err != nil {
				s.log.Warn("could not read a re-added task's start", "issue", read.issue.Key, "branch", ref, "error", err)
				return
			}
		}
		p := refs[ref]
		p.Start = start
		kept := false
		var proofErr error
		if ref == task.refs[0] && len(mergedHeads) != 0 {
			kept, proofErr = ghbranch.TaskStartKeeps(ctx, github, repo, start, p.Head, mergedHeads)
		}
		if proofErr == nil && !kept {
			p.Unkept, proofErr = ghbranch.UnkeptTaskCommits(ctx, github, read.joins, task.refs[0]+claim.JoinBranchSuffix, start, p.Head, needHeads)
		}
		p.Unread = proofErr != nil
		refs[ref] = p
	}
}

func readdedTaskBase(ctx context.Context, github githubrest.Client, repo ghrepo.Repository, issue record.Issue, task readdTaskRead) ([]string, string, error) {
	var heads []string
	var first string
	for i, need := range task.needs {
		head := need
		if !commitid.Valid(head) {
			var err error
			head, err = ghbranch.Head(ctx, github, repo, need)
			if ghbranch.NoBranch(err) {
				continue
			}
			if err != nil {
				return nil, "", err
			}
		}
		if !commitid.Valid(head) {
			return nil, "", fmt.Errorf("GitHub gave no commit for %s", need)
		}
		heads = append(heads, head)
		if i == 0 {
			first = head
		}
	}
	if first != "" {
		return heads, first, nil
	}
	// A new need may not have a ref yet. The executor checks again against the actual start.
	base, err := ghbranch.TaskStartHead(ctx, github, repo, issue, task.refs[0], issue.DefaultBranch)
	if err == nil && !commitid.Valid(base) {
		err = fmt.Errorf("GitHub gave no commit for %s", issue.DefaultBranch)
	}
	return heads, base, err
}
