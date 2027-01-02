---
title: Guides for your repository
description: The files a repository holds to give its own guidance for each kind of change, which people, other agent tools and Legion's agents all read, and what Legion's agents do with them.
sidebar:
  order: 7
---

Your repository gives its own guidance for each kind of change in files that people and agent tools
already read. The same files serve a person, Claude Code, Codex, Oh My Pi and Legion's agents.
Legion adds no file name, no setting and no program for these guides. If your repository has no
guides, Legion works on it as before. A repository can also give each of Legion's roles a file of
its own ([below](#a-file-for-each-of-legions-roles)).

## What your repository holds

- **A guide for each kind of change** where a competent engineer could miss something. A kind can
  be a component, such as your Pulumi programs, or something that can occur in any file, such as a
  grant of access. Write the guide as an Agent Skill, a `.claude/skills/<name>/SKILL.md` file whose
  `description` says which changes it covers. Keep it short. Say what a good change does and why,
  what proves it works, and what a review must catch.
- **A pointer in the root agent file**, which every agent tool loads: `AGENTS.md`, or `CLAUDE.md` if
  there is no root `AGENTS.md`. The pointer says where the guides are listed, and does not list
  them.
- **A list for people** at the start of `CONTRIBUTING.md` if you have many guides or they live in more
  than one place. Give each guide's name and the changes it covers on one line.
- **Review checks for the whole repository**, in a file such as `review.md`, only for a check that
  applies to every kind of change. A rule that an author must design for goes in a guide, not only
  in the review checks.

Use an `AGENTS.md` or `CLAUDE.md` in a subdirectory for rules that apply to that directory.

## An example

In this repository, the root `AGENTS.md` points to the list at the start of `CONTRIBUTING.md`.
That list says the `pulumi` guide covers changes to the Pulumi programs.

```text
.
├── AGENTS.md
├── CONTRIBUTING.md
├── review.md
├── .claude/
│   └── skills/
│       └── pulumi/
│           └── SKILL.md
└── infra/
    └── AGENTS.md
```

The `pulumi` guide could read:

```markdown
---
name: pulumi
description: Use for changes to this repository's Pulumi programs.
---

## What a good change does

Keep existing resource names unless the change requires a rename. Pulumi uses those names to
track resources, so a rename can cause a replacement.

## What proves it works

From `infra/`, run `pulumi preview --stack test`. Include the preview output in the pull request
and say which resource changes you expect.

## What a review must catch

Request changes if the preview shows a replacement or deletion that the pull request does not
explain.
```

## What Legion's agents do with them

Each agent finds the guide list where the root agent file points, or at the start of
`CONTRIBUTING.md` if there is no pointer. It matches guides by what the change does, not just by
which paths it touches. A new access grant in a Pulumi program can match both the Pulumi guide and
an access guide. The agent matches again if another kind of work comes up. It reads each matched
guide in full, plus every `AGENTS.md` or `CLAUDE.md` in or above a directory the change touches.
It follows the instructions each file gives for its role.

- The planner lists the matched guides and agent files in each task of the plan. The architect does
  the same for any task it writes.
- The implementer follows the guides and runs their checks for a developer. It follows your
  repository's pull request format alongside Legion's own, and includes each command and its output
  in the pull request body.
- The tester runs a guide's test itself if the evidence is missing or does not cover the part of
  the system the change affects.
- The reviewer reads the root agent file, the guide list, the matched guides, the agent files for
  the changed directories and their parents, the review checks and your pull request template from
  the pull request's base branch. A change cannot set the rules it is reviewed by. The reviewer
  judges any new or edited rule as a proposal. It requests changes for a broken practice in a
  guide, missing evidence for a test a guide requires, a failed review check, or a section or line
  of your pull request template that the body leaves out. It cites the rule in each finding and
  lists the paths of the guides, agent files, review checks and template it applied on one line of
  the review.

A change to a guide governs pull requests after it merges into their base branch. Legion's reviewer
applies the same repository rules to each pull request it reviews. You don't need a separate CI
reviewer to apply those rules to Legion's work.

Read the [part every Legion role gets](https://github.com/cybermonklabs/legion/blob/main/packages/daemon/internal/prompts/roles/common.md), whose workflow says how a role finds and reads your guides.

## A file for each of Legion's roles

Every project can hold one file for each of Legion's roles in its repository,
at `.legion/roles/<role>.md`: `architect.md`, `planner.md`,
`implementer.md`, `tester.md`, `reviewer.md`, `merger.md` and `controller.md`. Each time the daemon
launches the role it gives it the file as the default branch's newest commit holds it, and puts it in
the role's instructions after Legion's own role text. For that repository's work the file applies
over Legion's text, except where it would change the role's task, its handoff or its `legion`
commands. A direction in the file to use a merge queue applies only while the base branch has that
queue. No setting names the file.

- The architect, planner, implementer, tester, reviewer and merger read the file of their issue's
  repository, from the default branch that the issue records. They never read it from the issue's
  branch, so a pull request cannot change the rules it is reviewed by. One `architect.md` serves a
  tree's root architect and each child's architect.
- The controller reads the file of its project's default repository in Dispatch, from that
  repository's default branch. A project with no default repository gives the controller no file.
  The controller you start with `legion controller start` gets the file from the daemon.
- Without a repository file for a built-in role, its launch uses Legion's text alone. A custom task role takes its
  block from the selected plan version. When the plan gives no block for that role, the daemon
  resolves the role file from the default branch at launch.
- The daemon keeps the commit each repository branch points to and reuses role files it already read at that commit.
  Where the webhook listener runs with `ENVOY_GITHUB_REPOSITORY_CACHE=on`, a push to the branch makes the next launch check the head again.
  If a lookup starts within 30 seconds of a push and GitHub may still be behind, the daemon can check again after three seconds.
  If no push reaches the daemon, the next launch after 30 minutes checks the head.
- If GitHub does not answer a read, the launch uses the copy the daemon last read, and the daemon
  logs a warning naming the repository and the role. If the daemon has no earlier copy, the launch
  fails and the daemon retries it.

The file's YAML front matter can say how it applies, with `mode`:

```markdown
---
mode: replace
---

| Kind of issue | Invoke |
| --- | --- |
| A change to the web app | `skill://ce-dogfood` |
```

- `mode: overlay`, which a file with no front matter or no `mode` also gets, puts the file after
  Legion's role text, as above.
- `mode: replace` puts the repository file in place of the role's own text. Issue roles keep the issue and common parts, and architects also keep the operations part with the root goal-check instructions. The controller keeps the common part and its headless or terminal launch part. The file follows the parts Legion keeps. The daemon still sends each task's instructions and the applicable GitHub review instructions.
- Any other `mode`, or front matter that no line of `---` closes, counts as a read that fails: the
  launch uses the copy the daemon last read, or fails when there is none. The model never sees the
  front matter.

Write the file short: a map from each kind of issue in your repository to the workflow skill the
role invokes for it, and your repository's own rules for the role.

A role that works your repository's checkout finds the repository's skills where its harness finds
them, in `.omp/skills/` and `.claude/skills/`. The controller works no checkout, so the daemon
reads those two directories of the project's default repository at the commit it reads
`controller.md` at, and the controller is offered each skill with every file of its directory. A
controller the daemon launches gets them at its registration; `legion controller start` writes them
into the controller's own directory before its Oh My Pi starts.

A launch uses a changed role file or skill once the daemon reads the branch's new commit.
A role that is already running keeps the text it was launched with.
A role on Claude Code that resumes its session keeps the prompt of the launch that began that session.
It takes a changed role file at its next fresh session.

## A file that defines a role of its own

A file at `.legion/roles/<role>.md` whose name is none of Legion's roles, such as `fuzzer.md`,
defines a role that a task of an issue's plan in that repository may name. Its front matter names
the role's `type`, one of Legion's five or another label that follows the role grammar.
If it names a `model`, the deployment must list that model.
The text after the front matter gives the role its own instructions.
For `planning`, `implementation`, `testing` and `review`, the role receives Legion's instructions for the type before its own.
Give the role its assignment and limits in the plan or role file.
Such a file has no `mode`:

```markdown
---
type: testing
model: <a model the deployment lists>
---

Fuzz each parser the change touches for ten minutes, and fail with the inputs that break it.
```

To assign the role, give the task `role="fuzzer"` in the issue's `plan.md`.
Use `needs` for its inputs and, for a checking role, `attests` for the tasks whose work it judges.
By default, this release of Dispatch refuses the first `role` or `attests` of a plan document; it takes them where its servers run with `DISPATCH_CREATE_HELD_PLAN_FIELDS=on`, and a later release takes them by default.
See [The plan of an issue](/legion/legion/concepts/#the-plan-of-an-issue) for a complete plan.
