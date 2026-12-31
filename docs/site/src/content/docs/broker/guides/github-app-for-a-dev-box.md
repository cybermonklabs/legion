---
title: GitHub App for a development box
description: Register a GitHub App, store its key, and use its installation tokens from a development box.
sidebar:
  order: 10
---

# GitHub App for a development box

Use one GitHub App for one person. Store the private key of that App in the secret of the person.
The broker makes new installation tokens from the key each time a session reads the secret.

Replace each `<placeholder>` before you run a command.

## Register the App

Register the App on your own GitHub account, not on an organization. Sign in to GitHub, then open
this link:

```text
https://github.com/settings/apps/new?name=<person>-development-box&url=https://example.invalid&public=true&contents=write&pull_requests=write&issues=write&workflows=write&metadata=read
```

The link fills in the settings of the App. Make sure that the page shows the settings in this
reference list, then click **Create GitHub App**.

```yaml
name: <person>-development-box
url: https://example.invalid
public: true
permissions:
  contents: write
  pull_requests: write
  issues: write
  workflows: write
  metadata: read
webhook: off
```

GitHub sets webhooks off by default. Do not enable them. Do not add permissions.

The App must be public, because you install it on more than one account. GitHub lets other
accounts install a public App. Install it only on the accounts that the box must use.

## Generate a private key

1. Open the settings page of the App. GitHub opens it when you create the App.
2. Find the **App ID** on the **General** page. Record it.
3. Under **Private keys**, click **Generate a private key**.
4. GitHub downloads a `.pem` file. Move it to a folder that only you can read.

## Install the App

1. On the settings page of the App, open **Install App**.
2. Select an account that owns repositories that the box must use.
3. Select the repositories that the box must use.
4. Click **Install**.

Do these steps for each account that the box must use. If you do not own an organization, GitHub
sends your request to its owners. An owner must approve the request before the box can use the App.

## Tell the administrator which accounts the box uses

The broker makes tokens only for the accounts that the secret's `github-owners` tag lists, and
that the profile you ask for names. Anyone can install a public App. The tag stops a token for an
account that you did not choose.

You cannot change the tag. The deployment sets it when it creates your secret. Send the
administrator the account names where you installed the App. Ask them to add any account that the
deployment does not list.

The broker serves a `github-app` secret only through the profiles that the deployment's profiles
file declares for it, and refuses the secret by its own name when no profile names it. The
administrator declares your profiles with your secret: one of its own name, with the permissions
your App holds, and others that narrow it, such as `GITHUB_APP_<PERSON>_READ`, a read profile.

The broker returns one token for each installation that is not suspended, on an account that the
profile names. An installation on any other account gets no token.

## Store the App key

At Theorem, run [`store-github-app-key.sh`](https://github.com/theorem-labs/agent-infra/blob/main/box-identity/setup/store-github-app-key.sh) from the infrastructure checkout.
Supply your person name, App ID, `.pem` file and Theorem Google account.
Run the script with `--help` for the options supported by that checkout.

### Write the key with `agent-secrets`

Sign in to the broker and to the secret store as the owner of the secret.
On Google Cloud, clear the credential settings that can override your own `gcloud` configuration.
Select your own configuration and sign in to it before running `secret show` or `secret set`.

```sh
unset CLOUDSDK_AUTH_ACCESS_TOKEN GOOGLE_APPLICATION_CREDENTIALS CLOUDSDK_CORE_ACCOUNT
export CLOUDSDK_ACTIVE_CONFIG_NAME='<your gcloud configuration>'
gcloud auth login '<your email>' --configuration "$CLOUDSDK_ACTIVE_CONFIG_NAME"
```

Check the account in the first line the command prints.
See [Before you start](/legion/broker/guides/manage-a-secret/#before-you-start) for the full credential order.

Use `agent-secrets secret show NAME` to check the secret's `type` and `github_owners`.
An administrator must configure the secret with type `github-app` and the accounts that installed the App before you write.
An untyped secret can release the private key itself.
Do not set the private key until the broker uses the new tags.
If the secret was just retagged, check [what the broker answers after a write](/legion/broker/guides/manage-a-secret/#what-the-broker-answers-after-a-write).

From a session permitted to use the App's profile, send the App ID and the contents of its `.pem` file as JSON.
Replace `NAME`, `APP_ID` and `app.pem` with the secret name, App ID and local file path.
The example uses Google Secret Manager and requires both an `agent-secrets` release and a broker that support version confirmation.

```sh
python3 -c 'import json, pathlib, sys; print(json.dumps({"app_id": sys.argv[1], "private_key": pathlib.Path(sys.argv[2]).read_text()}))' APP_ID app.pem |
  agent-secrets secret set NAME --confirm-version
```

With `--confirm-version`, delete the local PEM file after the command exits successfully and the two version lines match.
On a different store, or until your client and broker both support version confirmation, omit `--confirm-version`.
Delete the local file after the write succeeds and the signed reread reports the `github-app` type.
If the write stands but the broker could not confirm it, keep the file and [ask the broker again without writing another version](/legion/broker/guides/manage-a-secret/#confirm-a-secret-version).
After using a personal Google sign-in on a development box or VM, remove it with `gcloud auth revoke '<your email>'`.

The broker returns a JSON value with one entry for each active installation. The account name of
each installation is the entry key.

```json
{
  "installations": {
    "<owner>": {
      "installation_id": 123,
      "token": "<token>",
      "expires_at": "2026-01-01T01:00:00Z"
    }
  }
}
```

The broker never returns the private key. Each time a session reads the secret, the broker makes a
new token for each installation. If GitHub refuses a token request, the broker returns
`MINT_FAILED` with the HTTP status code from GitHub.

## Keep each release until it expires

Each token is valid until its `expires_at` time, about one hour after the release. Keep the release
JSON and use it again until that time. Read the secret again only when the token expires.

Do not read the secret for each Git operation. Each read sends a request to GitHub for each
installation, and the secret store counts each read against its quota.

Keep the release in memory, or in a file that only your user can read.

## Configure Git

Your Git credential helper must get the release JSON with
`agent-secrets GITHUB_APP_<PERSON> -- <command>`, which runs `<command>` with the release JSON in
the `GITHUB_APP_<PERSON>` environment variable. The helper must read the repository owner from
the Git URL. Set `credential.useHttpPath` so that Git sends the URL path to the helper:

```sh
git config --global credential.https://github.com.useHttpPath true
```

The helper must select `.installations["<owner>"].token` from the release JSON that it keeps, and
write these two lines to Git:

```text
username=x-access-token
password=<token>
```

Do not put the token in the Git remote URL. Do not put the token in a command argument. Give the
token to Git on standard output.

## Use GitHub CLI

Get the release JSON through `agent-secrets`. Select the token for the owner that you will access.
Set `GH_TOKEN` only for the `gh` command that needs it. `jq -e` exits 1 when the release holds no
token for `<owner>`, so the command stops; `jq -r` alone prints `null`, exits 0, and `gh` sends
`null` as the token, which GitHub answers 401.

```sh
agent-secrets --reason "GitHub CLI <owner>" GITHUB_APP_<PERSON> -- sh -ceu '
token=$(printf %s "$GITHUB_APP_<PERSON>" | jq -er ".installations[\"<owner>\"].token") ||
  { echo "no token for <owner>" >&2; exit 1; }
GH_TOKEN=$token gh repo view <owner>/<repository>
'
```

The token expires at the time in `expires_at`. Read the secret again after the token expires.

## Give a narrowed token to another machine

A token you give to another machine, such as a virtual machine that must only read one
repository, must be narrowed. Ask for a profile that narrows the App's permissions, such as
`GITHUB_APP_<PERSON>_READ`, and narrow it further on the `agent-secrets` command that reads it:

- `--target <owner>` gives a token for the installation on that account only. The account must be
  one that the profile names.
- `--target <owner>/<repository>` limits the token to that repository of the account. Use the
  flag one time for each repository, all of one account, at most 100 times. A repository must be
  one that the profile reaches.

`--target` never widens a profile, and it narrows a run of that one name.
`agent-secrets` checks it before it asks for the secret: a target of two accounts exits 2, and
nothing is sent.
A target that the profile does not hold is refused `400 TARGET_REFUSED`, and the message names the
profile's accounts and repositories.

```sh
agent-secrets --reason "read <repository> on <machine>" GITHUB_APP_<PERSON>_READ \
  --target <owner>/<repository> -- sh -ceu '
token=$(printf %s "$GITHUB_APP_<PERSON>_READ" | jq -er ".installations[\"<owner>\"].token") ||
  { echo "no token for <owner>" >&2; exit 1; }
printf "%s\n" "$token"
'
```

In the `jq` key, write the account's login as GitHub writes it: the release names each
installation by that login, whatever case you type in `--target`.
A profile whose `github.value` is `token` puts that one account's token in the variable in place of
the JSON object of installations, so a command that sends it to GitHub in a header needs no `jq`.
Such a profile needs one account in effect: give `--target` when it names more than one.

The broker asks GitHub for the profile's permissions cut to what the App's installation holds, and
names each permission it left out in the release (`github_left_out`); `agent-secrets` writes one
line on stderr for each account, `the profile <NAME> left out <permissions> for <account>, since
the installation there does not hold them`, and runs the command.
A profile that asks for more than `metadata` and whose permissions the installation holds none of
but `metadata`, which every installation holds and which alone does nothing the profile is for,
or that names a repository the installation does not reach, is refused `422 PROFILE_MINT_REFUSED`;
an account the App is not installed on is refused with a message that says `has no installation
on` that account, `422 PROFILE_MINT_REFUSED` when the broker refuses the request, and
`502 MINT_FAILED` when the refusal comes as the broker reads the grant.
When a person approves the request, the broker makes these refusals before the approval request:
it makes the token that your read would get, reads GitHub's answer, and gives that token back to
GitHub at once, so no request waits and the person is not asked.
When GitHub does not answer the broker or refuses the App itself, or the check passes its time
limit, the request goes to the approver as before, and the refusal comes when the broker reads the
grant.
The broker gives out a token only when GitHub's answer shows that it holds no more than the profile
asked.

An `agent-secrets` of an earlier release took this narrowing as flags of its own, and sent it in the
request's `github_app` field. Until every client has moved to `--target`, the broker answers that
field as it did before profiles, for the services and people
`BROKER_GITHUB_APP_FIELD_REQUESTERS` names and for a person asking for their own App: it serves
the run as the profile of the stored secret it names that the caller may have at once, narrowed to
the account and repositories the flags name, and hands the command a real narrowed token outside
the airlock (`--github-read-only` asks for contents, metadata, pull requests, Actions runs, check
runs and commit statuses at read, each where the profile holds it). Your own App is answered this way only while
`BROKER_GITHUB_APP_FIELD_SECRETS` names it: that setting lists the stored Apps the deployment
lets this answer hand over outside the airlock, and unset it names none. A deployment that sets
`BROKER_GITHUB_APP_FIELD=off` refuses the field with `400 GITHUB_APP_FIELD_REMOVED` before it
writes anything or asks anyone, and so does every broker for an App that setting does not name,
for a requester the requester list does not name, and for a run it cannot serve that way, so such
a client runs nothing. This release refuses those
flags itself, with exit 2, and names `--target` and the profile form.

The target applies to this read only. The next read of the profile without `--target` gives the
token for every account and repository that the profile names. Keep a narrowed token apart from
the other tokens, so that you do not use one in place of the other.
