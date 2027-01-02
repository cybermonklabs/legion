# Ending a pod or an account at the hub

`envoy-admin hub end` ends one pod of a service for ever, or each token of a Google service account or an AWS role that was made up to now.
Use it when a token or a key has leaked.
What ends with it, and what goes on, is in the broker's guide under [The cut of a connection whose right has ended](../../../docs/site/src/content/docs/broker/operate.md#the-cut-of-a-connection-whose-right-has-ended).

```sh
envoy-admin hub end --pod 0f7c1c0e-1111-4222-8333-444455556666 \
  --reason 'its token leaked' \
  --cipher-url https://broker.example.test \
  --token-file /run/operator/token
```

For a Google service account, write `--account google:<email>` in place of `--pod`.
For an AWS role, write `--account` with the role's whole ARN.
Take the leaked key or the role's leaked credentials away first, since a token that is made later is let in.
An end of a role also keeps its good tasks out until each has a newer token, so replace them right after it.

The end has two halves.
By the broker's half the routes of the secrets broker refuse the ended one.
By the hub's half the NATS hub refuses it, and its open connections are cut within 10 seconds.
The command says `out` only where an answer proves both, or the hub's half in a stack without a secrets broker.

## The addresses

- `--cipher-url` is the secrets broker that signs connections in at the hub.
  Do not name a broker that cuts no connection, such as one that serves the routes alone: it answers `cut_off`, and the hub goes on letting the ended one in.

- `--login-url` is the login of the hub, where the stack has it as a program of its own.
  No release has that program yet, so leave the flag out.

- `--without-cipher` is for a stack that has the login and no secrets broker.
  Give it with `--login-url` and in place of `--cipher-url`, and the hub's half alone is `out`.
  If the answer names another program for the broker's half, the stack has a secrets broker, and the command asks for its address.

Each address must be https, or http on this machine.
The operator's token goes to these addresses and nowhere else: the command follows no redirect, and it only prints an address that an answer names.

A port without TLS can be forwarded to this machine with `kubectl port-forward` and named as `http://127.0.0.1:<port>`.
Who may forward one port of a pod reaches each port on the loopback of that pod.
Where a proxy to a database listens there, that right is worth as much as the database, so give it to the operator alone.

## What it says

For each address the output names the halves that its answer proves, since when the end counts, and how many machine logins and enrollments ended with it.
For an account it also names each pane that goes on, and the broker's guide says how to release one.
The last line is the result:

| Last line | Exit code | What to do |
| --- | --- | --- |
| `out: …` | 0 | Both halves stand. An ended pod goes on running, so delete it too |
| `NOT OUT YET: … Send the same command again.` | 75 | A database or a program did not answer. Send the same command again until it says `out` |
| `NOT OUT YET: … Add --login-url …` | 75 | The broker at `--cipher-url` cuts no connection. Name the program that does, or delete the pod |
| `NOT OUT YET: … Leave out --without-cipher …` | 75 | The stack has a secrets broker. Name it with `--cipher-url` |
| `NOT OUT: …` | 1 | The same command does not help. The lines above have the code and the reason of each refusal |

A wrong flag ends with 2, and nothing was sent.

The command sends the end once to each address, and it is you who sends it again.
Repeat the end of an account within two hours at most: each repetition also ends the tokens that were made in between, with the sessions that the account's machines have enrolled since.
