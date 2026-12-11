---
title: Secrets Broker
description: How agents get the secrets they need without holding long-lived keys, with a person approving what needs approval, or the model judge where a deployment runs one, and every grant recorded.
sidebar:
  label: Introduction
  order: 0
---

The Secrets Broker hands agent sessions the secret values they need, one request at a time, so an
agent never holds a long-lived API key. An agent asks for a secret by name; the broker decides from
the secret's owner and tier whether to grant it at once, refuse it, or ask someone: a person, who
approves or denies it on the broker's own page, which their Dispatch Inbox links to, or, for a key
its owner lets it decide, the model judge the deployment configured. A granted value reaches only
the session that asked, in the environment of the command it runs, and every request, decision and
use is
recorded. That command is the agent's choice and can read the value, so approve a secret only for
a session you would trust with the value itself. The command keeps the value in its environment
for as long as it runs; the grant's expiry or revocation stops the session from reading the value
again, not a command that already has it, and once the session's own person revokes a grant it
got without asking, that session asks before it gets those secrets again.

```sh
agent-secrets DEMO_API_KEY --reason "Deploy the example service" -- ./deploy.sh
```

That one command is all an agent runs. Everything else on this page explains what happens behind
it.

## Why it exists

- **No long-lived keys in agents.** An agent's environment, transcript and tools are the easiest
  place for a key to leak. With the broker, an agent session holds only a signing key of its own
  that dies with the session, and fetches a value for exactly the command that needs it.
- **A person approves what needs approval.** Each secret's owner and tier, two tags on the secret
  itself, say who gets it automatically and who needs a yes. The request waits in that
  person's Dispatch Inbox, where they already work, and one click there opens its page on the
  broker, where one more click approves it. A deployment may also run a model judge, which decides
  the keys whose own `judge` tag gives it seconds of them, each against its owner's guidance, and whose refusal is final;
  a person never sees such a request unless the judge cannot decide it
  ([Concepts](/legion/broker/concepts/#the-model-judge)).
- **Every grant is recorded.** Each approval rests on a signed, content-addressed record of who
  asked, for what, why, and who decided, which the broker re-verifies every time it releases a
  value.

## How a request flows

```mermaid
sequenceDiagram
    participant Agent as Agent session
    participant CLI as agent-secrets
    participant Helper as agent-secrets-helper
    participant Broker as Secrets Broker
    participant Judge as cipher-judge
    participant GitHub
    participant Model as The judge's model
    participant Dispatch
    actor Person as Approver
    Agent->>CLI: agent-secrets DEMO_API_KEY --reason 'deploy the demo service' -- ./deploy.sh
    CLI->>Helper: sign this request as my session
    Helper-->>CLI: signed request and proof
    CLI->>Broker: POST /v1/requests
    Broker->>Broker: read the secret's owner and tier
    alt granted at once
        Broker-->>CLI: granted
    else someone must decide
        opt the request names a GitHub profile
            Broker->>GitHub: list the App's installations, to check each account in effect
            GitHub-->>Broker: the installations, or none on an account
            Broker->>GitHub: mint the token the release would mint, cut to what the installation holds
            GitHub-->>Broker: that token, or a refusal
            Broker->>GitHub: revoke that token at once
            Broker-->>CLI: a profile GitHub refuses, or a cut that leaves nothing, is refused here, before the approval request
        end
        alt the broker holds the request for the judge
            Broker-->>CLI: pending, held for the judge, with no page
            CLI->>Broker: GET /v1/requests/{id}?wait=N, held while pending
            Judge->>Broker: GET /v1/judge/held as the caller judge
            Broker-->>Judge: held request, check facts, scope digest and policy revision; no value
            Judge->>Dispatch: the named issue with its project, spec, plan and approvals
            Judge->>Judge: issue check: open issue in the credential's projects
            alt issue check fails
                Note over Judge,Broker: hand-over to the key's owner, no model call or refusal
            else issue check passes
                Judge->>Dispatch: the cited ask, when present, as data
                Judge->>Model: this key's guidance, the request and target, and issue data
                Model-->>Judge: grant, deny or person
            end
            Judge->>Broker: POST /v1/judge/verdicts with the scope digest and policy revision
            Broker->>Broker: recheck the scope and policy, then commit the verdict
            Broker-->>Judge: granted, refused or handed to the person
        else a person decides
            Broker-->>CLI: pending, the approver its record names, and its page on the broker
            CLI->>Broker: GET /v1/requests/{id}?wait=N, held while pending
        end
        Note over Broker,Person: a request the judge could not decide goes to its approver, once
        Dispatch->>Broker: pending requests for the person signed in
        Person->>Dispatch: open the request in the Inbox
        Dispatch-->>Person: a link to the request's page on the broker
        Person->>Broker: Approve, signed in to the broker
        Broker-->>CLI: granted, at once, to the read it was holding
    end
    CLI->>Broker: POST /v1/grants/{id}/values
    Broker-->>CLI: the values, read fresh from the secret store
    CLI->>Agent: run ./deploy.sh with DEMO_API_KEY in its environment
```

The GitHub step is there only for a request that names a GitHub profile. The broker checks such a
request before the approval request, and nothing is written and nobody is asked where it refuses
one. It refuses four things with `422 PROFILE_MINT_REFUSED`: an account in effect that the App has
no installation on, a `value: token` profile on an account where the App has more than one
installation, a profile whose token GitHub refuses, for example for a repository the installation
does not reach, and a cut that leaves none of the profile's permissions but `metadata`. A target
outside the profile is refused earlier still, with `400 TARGET_REFUSED`. Where
the check reaches no verdict, for example because GitHub is out of reach or refuses the App itself,
or because the check passes its own time bounds, the request waits for its approver as it did
before, and the refusal comes when the grant is read
([Concepts](/legion/broker/concepts/#requests-and-grants)).

The judge's step is there only where a deployment configures one. It takes a request whose every
key that needs a decision has a `judge` tag and no `admin` tag. It grants
such a request or refuses it for good, and a request it cannot decide goes to the approver once;
every other request waits for its person exactly as it does today
([Concepts](/legion/broker/concepts/#the-model-judge)).

On a machine, `agent-secrets-helper` holds each agent session's key and signs for it. In a
container (a **box**) the container holds its own key, and in Kubernetes each Legion worker pod
does; the request flow is the same. [Run an agent in a
container](/legion/broker/guides/run-an-agent-in-a-container/) shows a box's setup.

## The pieces

| Piece | What it does | Where it runs |
| --- | --- | --- |
| Secrets Broker (`envoy-broker`) | Enrolls sessions, decides each request from the secret's owner and tier, records requests and decisions, and releases granted values. | One or more identical stateless processes behind one address, beside Postgres and the secret store. |
| `agent-secrets` | The command an agent runs to use a secret, the tool people and launchers use to log machines in and inspect sessions, the tool people list and revoke their machine logins and live grants with (`machine list`, `grant list`), and the tool that manages the secrets themselves, under whatever cloud credential the store's IAM lets write them. | Wherever agents run, and a person's own machine. |
| `agent-secrets-helper` | A per-user daemon that holds each host agent session's key, enrolls it, and signs for it. | Each machine that runs agents directly. |
| Dispatch | Shows people the requests waiting on them, each secret request linking to its page on the broker; takes a machine login's typed code and relays the person's decision; lists each person's live grants (those whose approver is the person or their group, and those of the sessions that act for them now) and relays the person's revokes; and answers the broker's judge with the issue a request's reason names and that issue's spec document. | Dispatch's server and web app. |
| Legion | Enrolls every worker pod it runs on Kubernetes, so a phase worker can use `agent-secrets` like any other session. | Legion's daemon. |

## How it fits with Legion and Dispatch

[Dispatch](/legion/dispatch/) is where people see what waits on them: its Inbox lists **Credential
requests** beside the asks waiting on them, each secret request a link to its page on the broker,
its machine-login page takes a machine's code, and its Settings page lists a person's live grants:
those whose approver is the person or their group, and those of the sessions that act for them
now. A person approves a secret request on the broker's own page, signed in to the broker
itself, never through Dispatch. The broker writes nothing in Dispatch: Dispatch's server reads
what waits on the signed-in person, and relays that person's machine-login decisions and revokes.
The broker's reads of Dispatch are few.
Its separate judge reads the issue a request's reason names: its title, status and project, its
spec, plan and approvals, then the cited ask as data only if the issue check passed.
Only a reason naming an open issue of a project the requester's credential names reaches the model;
otherwise the request goes to its owner with no model call or refusal.
For a Legion worker pod's request for a shared secret the broker reads the assignee of the issue
the pod's claim names, and the token exchange reads a person's project access.
None of them reads anything that belongs to a person.

[Legion](/legion/legion/) runs agents. When its Kubernetes runtime is configured with the broker,
the Legion daemon logs itself in with its own Kubernetes ServiceAccount token, which no person
approves, and enrolls every worker pod it starts, so each pod's agent gets only the grants of that
pod. See [how Legion, Dispatch and the broker fit together](/legion/how-it-fits/).

## Where to go next

- [Quickstart](/legion/broker/quickstart/): use a secret from an agent session, and see what the
  approver sees.
- [Walkthrough](/legion/broker/walkthrough/): one secret request, from the agent's ask through its
  approval on the broker's own page to the command that runs with it.
- [Concepts](/legion/broker/concepts/): sessions, machine logins, owner and tier, grants, approvals
  and the audit record.
- Guides: [manage a secret](/legion/broker/guides/manage-a-secret/),
  [create a GitHub App for a development box](/legion/broker/guides/github-app-for-a-dev-box/),
  [approve a request](/legion/broker/guides/approve-a-request/),
  [log a machine in](/legion/broker/guides/log-a-machine-in/),
  [run an agent in a container](/legion/broker/guides/run-an-agent-in-a-container/),
  [revoke a session or a grant](/legion/broker/guides/revoke-a-session/), from Dispatch or from your
  shell (`agent-secrets machine list`, `agent-secrets grant list`),
  [run the broker locally](/legion/broker/guides/run-locally/), and
  [troubleshooting](/legion/broker/guides/troubleshooting/).
- [Operating the broker](/legion/broker/operate/): configuration, dependencies, health and logs.
- Reference, generated from the code: [`agent-secrets` CLI](/legion/broker/reference/cli/),
  [HTTP API](/legion/broker/reference/api/), [configuration](/legion/broker/reference/config/),
  and [error codes](/legion/broker/reference/errors/).
