import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { IDENTITY_VAR, machineIdentity } from "../environment";

interface MachineIdentities {
  readonly identities: readonly {
    readonly kind: string;
    readonly clients: readonly string[];
    readonly variables: readonly { readonly name: string; readonly example: string }[];
  }[];
}

const CORPUS = JSON.parse(
  readFileSync(
    new URL(
      "../../../envoy/internal/cipherclient/testdata/machine-identities.json",
      import.meta.url
    ),
    "utf8"
  )
) as MachineIdentities;

const KINDS = CORPUS.identities.filter((identity) => identity.clients.includes("typescript"));

// If this test fails because it is brittle, delete it.
test("every machine identity reads the corpus's variables in order", () => {
  expect(KINDS.length).toBeGreaterThan(0);
  for (const { kind, variables } of KINDS) {
    const env: Record<string, string> = { HOME: "/home/example", [IDENTITY_VAR]: kind };
    for (const { name, example } of variables) {
      expect(() => machineIdentity(env)).toThrow(`${name} is required by ${IDENTITY_VAR}=${kind}`);
      env[name] = example;
    }
    expect(machineIdentity(env)).toBeDefined();
  }
  const kinds = KINDS.map(({ kind }) => kind);
  expect(() => machineIdentity({ [IDENTITY_VAR]: "no-such-kind" })).toThrow(
    `${IDENTITY_VAR} names no identity this machine can prove; it takes ${kinds.slice(0, -1).join(", ")} or ${kinds.at(-1)}`
  );
});
