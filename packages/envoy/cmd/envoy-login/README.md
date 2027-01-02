# The login of the hub in a program of its own

`envoy-login` decides the sign-ins at the NATS hub outside the secrets broker, by the same code.
This release judges: it listens in the hub's second queue, logs for each sign-in what it would have answered, and answers nobody.
It stores nothing, and it can be stopped at any moment.

The broker's guide says [what a deployment sets before the program starts, what its settings are and how to compare it with the broker](../../../../docs/site/src/content/docs/broker/operate.md#a-judge-beside-the-broker).

## Ports

The program serves three routes at `ENVOY_LOGIN_METRICS_LISTEN_ADDR`, and no others:

| Route | Answer |
| --- | --- |
| `GET /readyz` | 200 while the program is in the second queue of today's servers. Else 503 and one line that says what it waits for. |
| `GET /livez` | 200 while the program works, also while it waits. |
| `GET /metrics` | The broker's series `broker_nats_callout_...` and `broker_nats_path_pool_...`, and `envoy_login_look_failed`. |

## By hand

Without a command the program reads its settings from the environment.
A wrong one ends it with code 1 and one line that names the setting:

```sh
ENVOY_LOGIN_MODE=judge envoy-login
```

`envoy-login migrate` makes the login's tables for a setup without the broker, and `envoy-login --help` describes both.
