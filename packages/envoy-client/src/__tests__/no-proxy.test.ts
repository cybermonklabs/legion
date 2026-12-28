import { expect, test } from "bun:test";
import { restoreEnvironment } from "@legion/test-fixtures/environment";
import { startStubProxy } from "../../test/stub-proxy";
import { noProxyEntry } from "../no-proxy";

const BYPASS_LISTS = ["no_proxy", "NO_PROXY"];
restoreEnvironment(BYPASS_LISTS);
const DIRECT_BOUND_MS = 15_000;

const ROWS: readonly (readonly [
  url: string,
  lists: Readonly<Record<string, string>>,
  entry: string | undefined,
])[] = [
  ["https://dispatch.invalid/", {}, undefined],
  ["https://dispatch.invalid/", { no_proxy: "*" }, "no_proxy *"],
  ["https://dispatch.invalid/", { no_proxy: "", NO_PROXY: "*" }, "NO_PROXY *"],
  ["https://dispatch.invalid/", { no_proxy: "other.example", NO_PROXY: "*" }, undefined],
  ["https://dispatch.invalid/", { no_proxy: "a.example, .invalid" }, "no_proxy .invalid"],
  ["https://dispatch.invalid/", { no_proxy: "*.INVALID" }, "no_proxy *.INVALID"],
  ["https://dispatch.invalid/", { no_proxy: "patch.invalid" }, undefined],
  [
    "https://dispatch.invalid/",
    { no_proxy: "dispatch.invalid:443" },
    "no_proxy dispatch.invalid:443",
  ],
  ["https://dispatch.invalid/", { no_proxy: "dispatch.invalid:8443" }, undefined],
  ["https://dispatch.invalid/", { no_proxy: "a.example\tinvalid." }, "no_proxy invalid."],
  ["https://dispatch.invalid/", { no_proxy: "10.0.0.0/8" }, undefined],
  ["https://127.0.0.1:1/", { no_proxy: "127.0.0.0/8" }, "no_proxy 127.0.0.0/8"],
  ["https://127.0.0.1:1/", { no_proxy: "127.0.0.1" }, "no_proxy 127.0.0.1"],
  ["https://127.0.0.1:1/", { no_proxy: "127.0.0.1:2" }, undefined],
  ["https://127.0.0.1:1/", { no_proxy: "localhost" }, undefined],
  ["https://[::1]:1/", { no_proxy: "[::1]" }, "no_proxy [::1]"],
  ["https://[::1]:1/", { no_proxy: "::1/128" }, "no_proxy ::1/128"],
  ["https://k.invalid/", { no_proxy: "K.INVALID" }, "no_proxy K.INVALID"],
  ["https://k.invalid/", { no_proxy: "\u212A.invalid" }, undefined],
  ["https://127.0.0.1:1/", { no_proxy: "127.0.0.0/8/extra" }, undefined],
  ["https://127.0.0.1:1/", { no_proxy: "127.0.0.0/33" }, undefined],
  ["https://127.0.0.1:1/", { no_proxy: "::ffff:127.0.0.1/95" }, undefined],
  ["https://127.0.0.1:1/", { no_proxy: "::ffff:127.0.0.0/104" }, "no_proxy ::ffff:127.0.0.0/104"],
  ["https://127.0.0.1:1/", { no_proxy: "[::ffff:127.0.0.1]" }, "no_proxy [::ffff:127.0.0.1]"],
  ["https://[::ffff:127.0.0.1]:1/", { no_proxy: "127.0.0.1" }, "no_proxy 127.0.0.1"],
  ["https://dispatch.invalid/", { no_proxy: '""', NO_PROXY: "*" }, "NO_PROXY *"],
  ["https://dispatch.invalid/", { no_proxy: "''", NO_PROXY: "*" }, "NO_PROXY *"],
  ["https://dispatch.invalid/", { no_proxy: "''" }, undefined],
  ["https://[::1]:1/", { no_proxy: "::1%lo" }, undefined],
  ["https://127.0.0.1:1/", { no_proxy: "[127.0.0.0]/8" }, undefined],
  ["https://127.0.0.1:1/", { no_proxy: "[127.0.0.1]/32" }, undefined],
];

test.each(ROWS)(
  "for %s under %j, the bypass list entry it names is the one Bun skips the proxy for",
  async (url, lists, entry) => {
    for (const name of BYPASS_LISTS) delete process.env[name];
    Object.assign(process.env, lists);
    const proxy = startStubProxy(() => ({ status: 403, reason: "Forbidden", code: "COUNTED" }));
    try {
      const error = await fetch(url, {
        proxy: proxy.url,
        signal: AbortSignal.timeout(DIRECT_BOUND_MS),
      }).then(
        () => undefined,
        (caught: unknown) => caught
      );
      const named = noProxyEntry(new URL(url));
      expect(named === undefined ? undefined : `${named.variable} ${named.entry}`).toBe(entry);
      expect(proxy.connects).toHaveLength(entry === undefined ? 1 : 0);
      const code = Reflect.get(error as object, "code");
      if (entry === undefined) expect(code).toBe("ERR_PROXY_TUNNEL");
      else expect(["ENOTFOUND", "ECONNREFUSED", "EADDRNOTAVAIL"]).toContain(code);
    } finally {
      proxy.stop();
    }
  },
  DIRECT_BOUND_MS + 5_000
);
