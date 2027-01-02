**Outcome:** the operator of a deployment with two clustered hubs can link them, so that Envoy's message log and the stores beside it can be copied from the old servers to the new ones while both run.

**Why:** INFRA-7055 takes Envoy off today's servers. `envoy-infra log-move` (#23309) makes the copies as mirrors, and a mirror on the new servers has to reach the old ones. Nothing connected the two until now.

**Change:**
- A clustered hub takes the input `hubLink`, which makes one side of the link. The old servers open the connection, on port 7422 of the new ones, and sign in there with a key.
- The link carries the calls that make and end a mirror's reader, its flow control, and the messages of the nine moved stores. Nothing else crosses: no other call, and no program's message.
- On the new servers the link ends in an account of its own, `HUB_LINK`, in which no user sits. Only the old hub's pods reach its port.
- The old servers open and close the link by a reload. Only the key's seed needs their pods to start again. The new servers start again for their side of it.
- `envoy-infra log-move` takes the link's names and its list of stores from `natslayout`, so both use one definition.

**Proven by:**
- `TestTheMirrorsFillThroughTheHubLink` in `infra/core`, on an old server and a new one with the files that this change renders. The mirrors fill while programs write, each message under its own number, with more bodies than one window of flow control. A client with every right in a store's account reaches no other call of the old servers, a write on one side does not land on the other, and a forged message on a mirror's delivery subject is not taken. The link opens, closes and opens again by reloads.
- `TestTheChartRendersBothSidesOfTheHubLink` in `infra/gcp`: the chart's own rendering of both sides. `TestANewHubOpensTheLinksPortToTheOldHubsPodsAlone`, `TestAnOldHubTakesTheLinksSeedAndThenTheNewServers` and `TestAHubLinkRefusesASeedWithoutEchoingIt` hold the port, the order of the two deploys and the refusals.
- `TestTheCommandMovesTheDeclaredStores` in `infra/logmove`, with the names from `natslayout`.

**Not proven:**
- No deployed stack has the link yet, and no network policy of a real cluster has let it through.
- The live test has one server on each side. INFRA-7052's trial ran mirrors over such a link between clusters of three.

## Contract change census

| Contract | Producers | Readers | What a reader needs to change |
| --- | --- | --- | --- |
| The input `hubLink` of `ClusteredHub`, optional | the deployment's stacks | `infra/gcp` | Nothing. Without it no file, no port and no pod changes |
| The account `HUB_LINK` in the new servers' file, while the link is there | `natslayout.Layout.Linked` | the account gate, which reads the accounts from the hub's own file | Nothing. The file differs, so the gate compares the servers again after their restart |
| The name `$JS.OLD.API` on the old servers, for `$JS.API` | `infra/core` | the mirrors of `infra/logmove` | Done here. nats-server judges a call under it as the call itself, so nobody gets a right by it |
| The variable `NATS_HUB_LINK_SEED` of the old hub's pods | `infra/gcp` | nats-server, through the hub's file | Nothing. The file names it only once `hubLink.newServers` is set, in a later deploy |
| `auth.conf` of the old hub: the keys `mappings` and `leafnodes`, and in them that variable | `infra/core` | each program that reads the file as text: `core`, the account gate and the file's own entry (`natslayout.DeclaredGraphOf`, `WithFileEntry`), and `staticcensus`, which programs outside this repository use | Done here. They refused every variable, and take this one at this place alone. `staticcensus` refuses each other form of the two keys. A program outside that builds `staticcensus` needs this version before its deployment gets the link |

Searches: `git grep` over the whole repository for `PrepareConf(`, `ConfAllowance{` and `HubConfigAllowance(`, and `grep` in `packages/envoy` for `hubConfigVariables`, `natslayout.Declared(`, `ClusteredHubArgs` and `LayoutOf`.

Rollout: with the release, in the order that `packages/envoy/infra/docs/nats-hub.md` gives under "The link between the two sets of servers". Take it away again once the log has moved.

## Verification

@RUNS@

Checks: `dispatch results --issue INFRA-7055` at @HEAD@

Chain: @CHAIN@
