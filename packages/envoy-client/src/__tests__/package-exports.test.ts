import { expect, test } from "bun:test";
import { dispatchFirstSkillFile } from "@legion/envoy-client/dispatch-first";
import { settled } from "@legion/test-fixtures/wait";
import manifest from "../../package.json";

const ENTRIES: Readonly<Record<string, () => Promise<unknown>>> = {
  "./actor-text": () => import("@legion/envoy-client/actor-text"),
  "./bearer": () => import("@legion/envoy-client/bearer"),
  "./broker-credential": () => import("@legion/envoy-client/broker-credential"),
  "./consumer-delivery": () => import("@legion/envoy-client/consumer-delivery"),
  "./inbound-outage": () => import("@legion/envoy-client/inbound-outage"),
  "./delivery": () => import("@legion/envoy-client/delivery"),
  "./delivery-ledger": () => import("@legion/envoy-client/delivery-ledger"),
  "./dispatch-config": () => import("@legion/envoy-client/dispatch-config"),
  "./dispatch-execute": () => import("@legion/envoy-client/dispatch-execute"),
  "./dispatch-http": () => import("@legion/envoy-client/dispatch-http"),
  "./dispatch-cwd": () => import("@legion/envoy-client/dispatch-cwd"),
  "./dispatch-cli": () => import("@legion/envoy-client/dispatch-cli"),
  "./dispatch-command": () => import("@legion/envoy-client/dispatch-command"),
  "./dispatch-commands/check": () => import("@legion/envoy-client/dispatch-commands/check"),
  "./dispatch-commands/context": () => import("@legion/envoy-client/dispatch-commands/context"),
  "./dispatch-commands/decision-blocks": () =>
    import("@legion/envoy-client/dispatch-commands/decision-blocks"),
  "./dispatch-commands/document-targets": () =>
    import("@legion/envoy-client/dispatch-commands/document-targets"),
  "./dispatch-commands/links": () => import("@legion/envoy-client/dispatch-commands/links"),
  "./dispatch-owner": () => import("@legion/envoy-client/dispatch-owner"),
  "./dispatch-subscribe": () => import("@legion/envoy-client/dispatch-subscribe"),
  "./dispatch-session-directory": () => import("@legion/envoy-client/dispatch-session-directory"),
  "./dispatch-session-state": () => import("@legion/envoy-client/dispatch-session-state"),
  "./dispatch-picture-tools": () => import("@legion/envoy-client/dispatch-picture-tools"),
  "./dispatch-pictures": () => import("@legion/envoy-client/dispatch-pictures"),
  "./dispatch-first": () => import("@legion/envoy-client/dispatch-first"),
  "./envoy-config": () => import("@legion/envoy-client/envoy-config"),
  "./envoy-settings": () => import("@legion/envoy-client/envoy-settings"),
  "./errors": () => import("@legion/envoy-client/errors"),
  "./excerpt": () => import("@legion/envoy-client/excerpt"),
  "./frame-json": () => import("@legion/envoy-client/frame-json"),
  "./host/records": () => import("@legion/envoy-client/host/records"),
  "./host/records-native": () => import("@legion/envoy-client/host/records-native"),
  "./host/identity": () => import("@legion/envoy-client/host/identity"),
  "./host/frame-identity": () => import("@legion/envoy-client/host/frame-identity"),
  "./host/follows": () => import("@legion/envoy-client/host/follows"),
  "./host/follow-answers": () => import("@legion/envoy-client/host/follow-answers"),
  "./host/followed-topics": () => import("@legion/envoy-client/host/followed-topics"),
  "./host/placed": () => import("@legion/envoy-client/host/placed"),
  "./host/removals": () => import("@legion/envoy-client/host/removals"),
  "./host/saved-follows": () => import("@legion/envoy-client/host/saved-follows"),
  "./host/record-delivery": () => import("@legion/envoy-client/host/record-delivery"),
  "./host/record-runtime": () => import("@legion/envoy-client/host/record-runtime"),
  "./host/records-outage": () => import("@legion/envoy-client/host/records-outage"),
  "./host/session-inbox": () => import("@legion/envoy-client/host/session-inbox"),
  "./host/session-mail-host": () => import("@legion/envoy-client/host/session-mail-host"),
  "./host/session-mail-news": () => import("@legion/envoy-client/host/session-mail-news"),
  "./host/session-outage": () => import("@legion/envoy-client/host/session-outage"),
  "./host/session-registry": () => import("@legion/envoy-client/host/session-registry"),
  "./host/native-build": () => import("@legion/envoy-client/host/native-build"),
  "./host/native-registry": () => import("@legion/envoy-client/host/native-registry"),
  "./host/session-transport": () => import("@legion/envoy-client/host/session-transport"),
  "./host/transport-path": () => import("@legion/envoy-client/host/transport-path"),
  "./host/held-messages": () => import("@legion/envoy-client/host/held-messages"),
  "./host/dispatch-answer": () => import("@legion/envoy-client/host/dispatch-answer"),
  "./host/legacy-takeover": () => import("@legion/envoy-client/host/legacy-takeover"),
  "./host/card-correlation": () => import("@legion/envoy-client/host/card-correlation"),
  "./native/broker-sign-in": () => import("@legion/envoy-client/native/broker-sign-in"),
  "./native/clock": () => import("@legion/envoy-client/native/clock"),
  "./inbound-card": () => import("@legion/envoy-client/inbound-card"),
  "./inbound-connection": () => import("@legion/envoy-client/inbound-connection"),
  "./json-line-record": () => import("@legion/envoy-client/json-line-record"),
  "./launcher-client": () => import("@legion/envoy-client/launcher-client"),
  "./listener-relay": () => import("@legion/envoy-client/listener-relay"),
  "./lost-answer": () => import("@legion/envoy-client/lost-answer"),
  "./machine": () => import("@legion/envoy-client/machine"),
  "./nats-connection": () => import("@legion/envoy-client/nats-connection"),
  "./nats-credential": () => import("@legion/envoy-client/nats-credential"),
  "./nats-outage": () => import("@legion/envoy-client/nats-outage"),
  "./process-ancestry": () => import("@legion/envoy-client/process-ancestry"),
  "./process-exit": () => import("@legion/envoy-client/process-exit"),
  "./process-group": () => import("@legion/envoy-client/process-group"),
  "./registration-lane": () => import("@legion/envoy-client/registration-lane"),
  "./relay-frame": () => import("@legion/envoy-client/relay-frame"),
  "./relay-registration": () => import("@legion/envoy-client/relay-registration"),
  "./secret-file": () => import("@legion/envoy-client/secret-file"),
  "./shell-quote": () => import("@legion/envoy-client/shell-quote"),
  "./session-answers": () => import("@legion/envoy-client/session-answers"),
  "./session-mail": () => import("@legion/envoy-client/session-mail"),
  "./session-settings": () => import("@legion/envoy-client/session-settings"),
  "./slack-post": () => import("@legion/envoy-client/slack-post"),
  "./stale-asks": () => import("@legion/envoy-client/stale-asks"),
  "./stream-topics": () => import("@legion/envoy-client/stream-topics"),
  "./tmux-place": () => import("@legion/envoy-client/tmux-place"),
  "./tmux-place-cache": () => import("@legion/envoy-client/tmux-place-cache"),
  "./tmux-server": () => import("@legion/envoy-client/tmux-server"),
  "./tool-contract": () => import("@legion/envoy-client/tool-contract"),
  "./trade-failure": () => import("@legion/envoy-client/trade-failure"),
  "./transport": () => import("@legion/envoy-client/transport"),
  "./server-clock": () => import("@legion/envoy-client/server-clock"),
};

test("the written entries are the exports of package.json, beside those under ./test/", () => {
  const exported = Object.keys(manifest.exports).filter((entry) => !entry.startsWith("./test/"));
  expect(Object.keys(ENTRIES).sort()).toEqual(exported.sort());
});

test("the package exports its Dispatch startup entry", () => {
  expect(Object.keys(ENTRIES)).toContain("./dispatch-first");
  expect(dispatchFirstSkillFile("/skills-root")).toBe("/skills-root/dispatch-first/SKILL.md");
});

test.each(
  Object.entries(ENTRIES).map(
    ([entry, load]) => [`${manifest.name}/${entry.slice(2)}`, load] as const
  )
)("loads the shipped entry %s", async (entry, load) => {
  await settled(`the import of ${entry}`, load());
});

test("the build has an entry point for each module that the package exports from it", () => {
  const entries = new Set(manifest.scripts.build.split(" "));
  const missing = Object.values(manifest.exports).flatMap((target) =>
    "default" in target &&
    target.default.startsWith("./dist/") &&
    !entries.has(target.default.replace("./dist/", "src/").replace(/\.js$/, ".ts"))
      ? [target.default]
      : []
  );
  expect(missing).toEqual([]);
});
