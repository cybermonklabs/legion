---
title: Several repositories
description: Several repositories.
sidebar:
  order: 2
---
<span id="several-repositories"></span>

One Legion deployment can work issues across several GitHub repositories, under several owners,
with exactly one repository per issue — never two.
A change that spans repositories uses child issues, each in one repository.
Several children may share a repository, and each child's record follows the repository Dispatch resolves for it.
An issue may name any `owner/name`, and the account that installs a role's GitHub App decides what that role reaches.
Each role's gh bundle of its GitHub App holds at most one token for each owner that App is installed on,
and a worker in an issue pod sees only the owners both role Apps are installed on (below).
Each token is minted on that owner's installation with the role's own permissions cut to what the
installation is granted: the implement App's write set for the implementer, the merger and each
role of `roles` whose `github_app` is `implement`, the review App's review set for every other role.
The bundle holds one directory per owner the App is installed on, one more per owner a configured
rename moved a repository away from while the project serves the name it moved to, and one for the
issue's recorded owner, less each, save `GH_CONFIG_DIR`'s, whose lease GitHub definitively refuses.
An issue pod shows its roles the directories that both Apps' bundles hold.
The role's whole bundle reaches every repository its App reaches, whichever owner holds it, but none
of an owner whose directory is left out once any token it held has expired, and writes in each as
far as that owner's installation grants: a token is read-only where it grants reads alone.
The repository an issue names decides only which directory `GH_CONFIG_DIR` names: its owner's,
or, for a repository a configured rename moved, the directory of the owner it moved to.
The controller's bundle is the one bundle of read-only tokens.
Each token reaches every repository its own installation holds.
`legion gh`, the `gh` wrapper every pane and pod runs, reads the directory of the owner of the
repository a command names, and `git` reaches the same bundle through a credential helper that
picks a directory the same way, so a command naming an owner the App is not installed on is
refused there, not merely discouraged. The one exception is a `gh` read the wrapper knows (a
command such as `pr list` typed by its full name with each value its own word, a `gh api` GET,
or a `gh api graphql -f query=…` in the one form
[the deployment guide](https://github.com/cybermonklabs/legion/blob/main/docs/deployment.md#what-a-panes-gh-git-and-jj-are)
lists, whose query holds neither the word `mutation` nor `subscription`, in any case) that names
only such owners, names no repository a configured
rename moves, and reads no `github.com` remote of the working directory: it runs with
`GH_CONFIG_DIR`'s token, which GitHub lets read public data and that installation's own
repositories alone.

