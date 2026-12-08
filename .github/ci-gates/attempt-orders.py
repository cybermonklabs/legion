# The attempt_orders filter's gate: what job attempt-orders reads. Each leg runs one host's
# transition-cover file, whose rows drive that host's real code, in packages/claude-envoy or
# packages/pi-envoy, through the shared model and host code of packages/pi-shared and the Dispatch
# and Envoy clients of packages/envoy-client, so a change to any file of those four packages
# starts the job, on a pull request, on a merge group and on the daily run.
ORDERS = "attempt-orders"
ORDERS_STEP = "Test one shard of the attempt-order transition cover and seeded orders"

GATE = gate("attempt_orders", ORDERS, reads=reads(
    ("packages/claude-envoy/**", f"{at(ORDERS, ORDERS_STEP)} runs tests/attempt-orders-claude-transitions.ts "
                                 "and tests/attempt-orders-codex-transitions.ts there, whose drivers run the "
                                 "Claude Code and Codex hosts' router, turn state, channel queue and Stop"),
    ("packages/pi-envoy/**", f"{at(ORDERS, ORDERS_STEP)} runs test/attempt-orders-pi-transitions.ts there, whose "
                             "driver loads extensions/envoy.ts and its stores"),
    ("packages/pi-shared/**", "the three files run the model of packages/pi-shared/test/attempt-orders.ts and "
                              "its shards (test/attempt-order-shards.ts), and the hosts import @legion/pi-shared/*"),
    ("packages/envoy-client/**", "the hosts' Dispatch and Envoy clients, and "
                                 "`packages/pi-shared/test/attempt-orders.ts#keyedLayer` from @legion/envoy-client/test"),
    (CONTRACTS_SRC, "the hosts, the clients and the model import @legion/contracts (contracts exports.bun -> src)"),
    (TEST_FIXTURES_SRC, f"{at(ORDERS, ORDERS_STEP)} preloads @legion/test-fixtures/row-deadline, and the three "
                        "files and their drivers import @legion/test-fixtures"),
    ("skills/dispatch-first/SKILL.md", "packages/pi-envoy/extensions/envoy.ts reads it when it loads, "
                                       "`packages/pi-envoy/extensions/envoy.ts#DISPATCH_FIRST_CONTEXT`"),
) + envoy_client_dep("packages/claude-envoy, packages/pi-envoy and packages/pi-shared import "
                     "@legion/envoy-client/* (exports.bun -> src)")
  + bun_job(ORDERS) + bun_test_run(ORDERS, ORDERS_STEP))
