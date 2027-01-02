---
title: Follow Envoy's topics from a program
description: How a program of any language gets the messages of Envoy's topics with the command envoy-follow, which signs in with the program's own account and hands over each message by a POST.
sidebar:
  label: Follow from a program
  order: 10
---

A program that runs beside the command `envoy-follow` gets the messages of Envoy's topics: pushes to a
repository, changes of an issue, what a team's topic carries. The command signs in to Envoy with the
program's own account, follows the topics that you name, and sends each message to the program by a
POST on the same machine. There is no key to ask for and no permission to wait for.

An agent session does not need this command: it follows topics with `envoy topic follow`.

## What you need

- **An account that is the program's alone.** That is a Kubernetes service account in a cluster that your
  deployment of Envoy knows, or a Google Cloud service account in a project that it knows. One account
  is one program, with one list of topics. Envoy refuses an account that several programs share, such as
  the service account `default` of a namespace.
- **Three values from whoever runs your deployment:** the address of Envoy's message server, the
  audience for which a token must be signed, and the commit of an Envoy release.

Over an address that starts with `nats://`, the account's token is not encrypted on its way, unless the server itself
asks for encryption. Use such an address only inside your cluster, and only where whoever runs your deployment allows it.

## The first message, in Kubernetes

Save this as `watch.yaml`. Put your three values in the places of `ENVOY_ADDRESS`, `ENVOY_AUDIENCE` and
`ENVOY_COMMIT`, and name a repository of yours in the topic.

```yaml
apiVersion: v1
kind: ServiceAccount
metadata:
  name: watch
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: watch
data:
  watch.py: |
    import json
    from http.server import BaseHTTPRequestHandler, HTTPServer

    class Push(BaseHTTPRequestHandler):
        def do_POST(self):
            message = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
            if message["kind"] == "gap":
                print("messages may be missing: look once at everything", flush=True)
            elif message["kind"] == "message":
                print(message["topic"], message["payload"], flush=True)
            self.send_response(204)
            self.end_headers()

    HTTPServer(("127.0.0.1", 8080), Push).serve_forever()
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: watch
spec:
  replicas: 1
  strategy:
    type: Recreate
  selector:
    matchLabels:
      app: watch
  template:
    metadata:
      labels:
        app: watch
    spec:
      serviceAccountName: watch
      containers:
        - name: watch
          image: docker.io/library/python:3.14-slim
          command: [python, /program/watch.py]
          volumeMounts:
            - name: program
              mountPath: /program
        - name: envoy-follow
          image: ghcr.io/cybermonklabs/legion/envoy:ENVOY_COMMIT
          command:
            - envoy-follow
            - notifications.github.acme.app.>
            - --to
            - http://localhost:8080/
          env:
            - name: NATS_URLS
              value: ENVOY_ADDRESS
            - name: NATS_SERVICE_TOKEN_FILE
              value: /var/run/secrets/envoy/token
          volumeMounts:
            - name: envoy
              mountPath: /var/run/secrets/envoy
      volumes:
        - name: program
          configMap:
            name: watch
        - name: envoy
          projected:
            sources:
              - serviceAccountToken:
                  audience: ENVOY_AUDIENCE
                  expirationSeconds: 3600
                  path: token
```

Start it, and read what both containers say:

```sh
kubectl apply -f watch.yaml
kubectl logs deployment/watch --all-containers --follow
```

The command says under which name it follows, and what the topic leaves out:

```text
following as program_example_watch_3f9a1c07b2d46e5f8a90b1c2d3e4f506
  notifications.github.acme.app.>
    leaves out: messages of private projects; CI events
```

Then push to the repository. The program prints the topic of the push and its payload.

## On a machine in Google Cloud

Each `legion-envoy-v` release on GitHub has the command as `envoy-follow-amd64.tar.gz` and
`envoy-follow-arm64.tar.gz`, one program file for Linux with the licenses of what is in it. The
machine, or the pod with Workload Identity, runs as the program's own Google service account, and the
command asks Google for its token:

```sh
tar -xzf envoy-follow-amd64.tar.gz
NATS_URLS=ENVOY_ADDRESS NATS_SERVICE_GOOGLE_AUDIENCE=ENVOY_AUDIENCE \
  ./envoy-follow 'notifications.github.acme.app.>' --to http://localhost:8080/
```

Put a topic with `*` or `>` between quotes in a shell.

## What the program gets

The POSTs come one after the other. Each is a JSON object.

| Field | In | What it says |
| --- | --- | --- |
| `kind` | each | `message`, or `gap` where messages may be missing |
| `event_id` | each | The same when the same message or gap comes again |
| `topic` | `message` | The topic on which it was sent |
| `payload` | `message` | What was sent, as text. For an event of GitHub or Dispatch that is JSON in a text |
| `issued_at` | `message` | When it was sent, in milliseconds since 1970 |
| `since` | some `gap` | From when on messages may be missing, in milliseconds since 1970 |

A message has more fields than these, and later releases can add some: skip those that you do not know.

**Answer with a 2xx status once the message is handled.** After any other answer, or none within five
minutes, the same message comes again: after a second at first, and after a minute at most. The
ones behind it wait. So answer 2xx also to a message that the program will never be able to use. When
the program keeps refusing one, the command names it in its output.

**A message can come twice,** for example when the command stops before Envoy has heard that the message
is handled. A program that must not act on it twice keeps the `event_id` of what it has handled.

**A `gap` says: look once at everything that you watch.** It comes

- at the first start of a new program
- each time a topic comes onto the program's list, for example with a new version that follows one more
- at a start, if the program has handled no message that was sent since the start before it, or since its last change of
  topics. Nothing has to be missing then
- when a copy goes on after another one has run and ended, as after a rollout that went back. Nothing has to be missing
  then either
- after more than 72 hours away, since Envoy keeps messages for that long
- for a single message that cannot be read or whose text Envoy does not have any more

Where a project was private for a time and is public again, the messages of that time do not come, and no `gap` says so.
If a topic names that project, start the command again.

## What it can follow

A program can follow every topic that an agent can follow. It gets no message of a private project, and no mail to one
agent or role. The command says at its start what it does not follow and why, and follows the other topics all the same.
[Envoy](/legion/dispatch/envoy/) describes the topics.

The command asks for a refused topic again only at its next start. So start it again once the reason is gone, for example
once the project is public.

The list in the command is the whole list. To change it, start the command with the new topics. What was already on its
way for a topic that you took out still comes.

## Run one copy

Run one copy of the program at a time, as `replicas: 1` and `strategy: Recreate` above do. Two copies under one account
share one list and one place in it. So of two copies only the one that started last hands on messages. The older one
says `a newer copy of this program runs`, at its next message or within two minutes, and ends with an error after ten.

**To roll out a new version, start it as you started the old one.** The old copy can stop first, as with `Recreate`: what
is sent in between waits for the new copy. Or the new copy can start first: the old one then stops handing on messages by
itself, within about ten seconds. In those seconds a message can go to both.

**If the new version adds or leaves out a topic, let the old copy stop first,** as with `Recreate`. While both run, messages
of that topic can be missing, or go to the other copy alone. That also holds after a rollback, when the new version ends
and the old one goes on. The copy that goes on with the topic gets a `gap` after them.

If the new copy ends within those ten minutes, the old one goes on with its own list of topics. It can hand on again what
the new one has handed on already. Where the new copy is killed and cannot say goodbye, that takes five minutes.

Two cases have no `gap`. In both, a copy gets no answer to its change of the list, goes on without it after up to about a
minute and a half, and says so.

- Envoy has not taken the change: until it does, the copy also takes the messages of topics that only the other version
  follows. When that version runs again, it can miss them.
- Envoy has taken the change, and the copy ends before the answer comes: the next start does not tell the program that
  earlier messages of a new topic may be missing.

A copy that is started again counts as the newest. So two copies that something starts again each time they end take the
work from each other every ten minutes.

## When it does not work

| What the command says or does | What to do |
| --- | --- |
| It ends with the status 2 | An argument or a setting is wrong, and the line above its usage names which |
| `Envoy does not let in the account …` and it goes on trying | Ask whoever runs your deployment whether it knows the account's cluster or Google Cloud project. Envoy's login can also be down, and then the command gets in by itself later |
| `Envoy does not let in the account …` and it ends | The line names the fault, such as an account that several programs share. Give the program an account of its own |
| `no topic is left to follow` and it ends | The lines above it name the reason for each topic |
| `a newer copy of this program runs` and it hands on nothing | Another copy started later under the same account. Stop one of the two. In a rollout that happens by itself |
| `Envoy does not say whether a newer copy of this program runs` | Envoy cannot be reached, or its read service is older than the command or cannot read which copies run. Until it says so, messages can be missing without a `gap`, and a program at its first start gets none. Ask whoever runs your deployment |
| `no message is handed on: …` | The line names the reason, such as a topic of another copy that is still on the list. The command goes on by itself once the list is right, and without that after up to about a minute and a half |
| `the list of topics has not come right` | Envoy's read service does not answer, or cannot change the list. Messages go on, and can be missing without a `gap` until the list is right. If the command ends before that, its next start can lack the `gap` of a new topic. If that line comes again and again, ask whoever runs your deployment |
| `the program has not taken …` | The program answers that message with something else than a 2xx status, or does not answer |

While Envoy's read service is away or does not answer, messages can stop until it answers again. None is lost.

## If you run Envoy

Update Envoy's read service, `envoy-catchup`, to release 104.0.0 or later before the programs take a new `envoy-follow`.
An older one never says whether a newer copy of a program runs. After up to about 45 seconds the command goes on
without that word, but it changes no topic:

- messages can be missing without a `gap`
- a program still gets the messages of a topic that its new version leaves out
- a new program gets no messages at all

Wherever programs run, set `ENVOY_CATCHUP_OLD_MAIL_GIB` to 2 or more in each replica of Envoy's read service,
`envoy-catchup`. One of them then reads old mail for all programs and agents. Two kinds of programs need it:

- one that lacks more than 256 messages, which a busy topic can send during a short stop;
- one that was away for more than 72 hours.

Without it, such a program gets none of its messages and no `gap`, and the alert `envoy_catchup_reader_silent` fires. A
replica with this setting needs more memory, and the message servers need the consumer `catchup-old-mail`:
[Old mail](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/catchup/README.md#old-mail) has the
numbers and says what makes that consumer.
