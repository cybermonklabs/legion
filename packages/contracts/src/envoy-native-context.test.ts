import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import path from "node:path";
import { contextId, type EnvoyContextAuthority } from "./envoy-native-context";
import { sha256Hex } from "./sha256";

interface Row extends Omit<EnvoyContextAuthority, "member"> {
  readonly name: string;
  readonly sid: string;
  readonly member?: EnvoyContextAuthority["member"];
}
const fixture = JSON.parse(
  readFileSync(path.join(import.meta.dir, "../fixtures/envoy-native/context.json"), "utf8")
) as {
  vectors: (Row & { json: string; ctx: string })[];
  refused: Row[];
};

test("each context id is its vector's, sorted bytewise and changed by read_only, the session, the owner, the generation, on_behalf_of and member", () => {
  for (const row of fixture.vectors) {
    expect({ name: row.name, ctx: contextId(row.sid, authorityOf(row)) }).toEqual({
      name: row.name,
      ctx: row.ctx,
    });
    expect(sha256Hex(new TextEncoder().encode(row.json))).toBe(row.ctx);
  }
});

test("a context id refuses each refused vector's owner, generation, on_behalf_of or member, and quotes no text", () => {
  for (const row of fixture.refused) {
    const refusal = refusalOf(() => contextId(row.sid, authorityOf(row)));
    expect({ name: row.name, refused: refusal !== undefined }).toEqual({
      name: row.name,
      refused: true,
    });
    for (const text of [row.owner, row.on_behalf_of, row.member ?? ""]) {
      if (text !== "") expect(refusal).not.toContain(text);
    }
  }
});

test("an authority whose members are getters gets its vector's context id", () => {
  for (const row of fixture.vectors) {
    const authority: EnvoyContextAuthority = new (class {
      get scope() {
        return row.scope;
      }
      get read_only() {
        return row.read_only;
      }
      get projects() {
        return row.projects;
      }
      get owner() {
        return row.owner;
      }
      get binding_generation() {
        return row.binding_generation;
      }
      get on_behalf_of() {
        return row.on_behalf_of;
      }
      get member() {
        return row.member ?? "";
      }
    })();
    expect({ name: row.name, ctx: contextId(row.sid, authority) }).toEqual({
      name: row.name,
      ctx: row.ctx,
    });
  }
});

test("a context id refuses a generation that is no whole number, and text with no UTF-8 encoding", () => {
  const authority: EnvoyContextAuthority = {
    scope: "projects",
    read_only: false,
    projects: [],
    owner: "",
    binding_generation: 0,
    on_behalf_of: "person:alex@example.com",
    member: "",
  };
  expect(() => contextId("ses_a", { ...authority, binding_generation: 1.5 })).toThrow();
  expect(() => contextId("ses_a", { ...authority, binding_generation: Number.NaN })).toThrow();
  expect(() => contextId("ses_a", { ...authority, projects: ["\ud800"] })).toThrow();
  expect(() => contextId("ses_\udc00", authority)).toThrow();
});

function authorityOf(row: Row): EnvoyContextAuthority {
  return { ...row, member: row.member ?? "" };
}

function refusalOf(call: () => unknown): string | undefined {
  try {
    call();
    return undefined;
  } catch (error) {
    return (error as Error).message;
  }
}
