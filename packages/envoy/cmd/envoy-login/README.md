# The login of the hub in a program of its own

`envoy-login` decides the sign-ins at the NATS hub outside the secrets broker, by the same code.
`ENVOY_LOGIN_MODE` says what it does:

- `judge`: it listens in the hub's second queue, logs for each sign-in what it would have answered, and answers nobody.
  It stores nothing.
- `answer`: it stands in the login's queue beside the broker, and the hub gives each sign-in to one of the two.

In both modes it can be stopped at any moment while the broker answers the hub.

The broker's guide says [what a deployment sets before the program starts, what its settings are and how to compare it with the broker](../../../../docs/site/src/content/docs/broker/operate.md#a-judge-beside-the-broker), and [how a program that answers starts and stops](../../../../docs/site/src/content/docs/broker/operate.md#a-program-that-answers-beside-the-broker).

## Ports

The program serves three routes at `ENVOY_LOGIN_METRICS_LISTEN_ADDR`, and no others:

| Route | Answer |
| --- | --- |
| `GET /readyz` | A judge: 200 while it is in the second queue of today's servers. A program that answers: 200 from the moment at which today's servers have taken it until its stop, also while the hub is away. Else 503 and one line that says what it waits for. |
| `GET /livez` | 200 while the program works, also while it waits. |
| `GET /metrics` | The broker's series `broker_nats_callout_...` and `broker_nats_path_pool_...`, `envoy_login_look_failed`, and, where it answers, `envoy_login_cipher_last_contact_timestamp_seconds` and the series `broker_nats_cut_...`. |

## By hand

Without a command the program reads its settings from the environment.
A wrong one ends it with code 1 and one line that names the setting:

```sh
ENVOY_LOGIN_MODE=judge envoy-login
```

`envoy-login migrate` makes the login's tables for a setup without the broker, and `envoy-login --help` describes both.
