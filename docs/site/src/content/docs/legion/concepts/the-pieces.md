---
title: The pieces
description: The pieces.
sidebar:
  order: 1
---
<span id="the-pieces"></span>

- **The Legion daemon** is one process an operator runs with `legion start`. It reads Dispatch's
  issue events and GitHub's pull request, review and CI events, decides which phase each issue is
  in, and starts and stops the agents that do the work. It keeps its own record in Postgres, so a
  restart picks up where it left off. It never writes code; the merge is the merger agent's request
  under the repository's rules.
- **Agents** are [Oh My Pi](https://github.com/cybermonklabs/oh-my-pi) sessions. Under the Kubernetes
  runtime each issue runs in one pod of its own, from one published worker image: every agent of
  the issue runs in that pod, each in Linux namespaces of its own, and talks to the daemon over a
  connection the pod dials back. A phase worker's role may run on Claude Code instead, under either
  runtime (`worker_backends` in `legion.yaml`); it does the same work through the same `legion`
  tool and keeps its conversation the same way.
- **[Dispatch](/legion/dispatch/)** is where people and agents meet: the issue, its spec, the
  questions an agent asks you, the approvals, the messages and the status everyone reads. Legion
  never reads or writes a GitHub issue.
- **GitHub** holds the code: one branch, `legion/<KEY>`, and one pull request per issue, in the
  issue's repository. Each issue targets one repository, the one Dispatch resolves for it (its
  own, else its nearest ancestor's in its own project, else the project's default repository,
  which is set in Dispatch), which Legion records, with that repository's default branch as GitHub
  names it, when it first records the issue. The record then follows Dispatch: a later change of
  the issue's repository moves it onto the new one when GitHub answers, at that moment, that both
  role Apps are installed there ([The project's repositories](/legion/legion/running-legion/#the-projects-repositories)),
  and a configured rename's pass writes the new name (`repository_renames`) over the old one.
  Legion acts there through two GitHub Apps, so the account that reviews a change is never the one
  that wrote it. The daemon creates a root's branch at the recorded default branch (`main`,
  `develop` or `release/v7.1` alike) when it admits the root, before its architect starts, and a
  child's when the child starts its first step in its tree, so no agent's push is the one that
  creates a branch: GitHub can refuse that push on a large repository. An issue's workspace with
  no branch to start from starts at that default branch too. A pull request or push names its
  repository, and counts for an issue only in the issue's own, which under `repository_renames`
  is either name of a configured pair. A pull request's head branch must live in the repository
  its event names, as GitHub names both at the time. So a fork's pull request on a branch named as
  the issue's counts for no issue, a fork the organization owns included, and neither does a
  pull-request event that names no head repository. After a transfer under `repository_renames`,
  a pull request of the repository it moved to whose head is a repository at the name it moved
  from counts for no issue either. A repository at a configured pair's old name is still one of
  the issue's own names, though: a pull request whose base and head are both that repository
  counts for the issue.

