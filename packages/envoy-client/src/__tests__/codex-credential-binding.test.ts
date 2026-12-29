import { describe, expect, test } from "bun:test";
import type { RequestCredential } from "../bearer";
import { bindCodexCredential } from "../codex-pane";

const A = "019a0f3c-5b1e-7d2a-9c4f-0b1d2e3f4a5b";
const B = "019b7e21-6c2f-7e3b-8d5a-1c2e3f4a5b6c";
const POD_SESSION = "019c0000-1234-7000-8000-000000000001";

function stubCredential(): RequestCredential {
  return {
    scheme: "Bearer",
    headers(_method, _url, session) {
      return { Authorization: `Bearer stub-for-${session ?? "none"}` };
    },
    secret: () => "stub-secret",
  };
}

describe("bindCodexCredential", () => {
  test("two overlapping sessions see their own identity through the dynamic accessor", async () => {
    const base = stubCredential();

    let idA = POD_SESSION;
    const credentialA = bindCodexCredential(base, A, () => idA);

    let idB = B;
    const credentialB = bindCodexCredential(base, B, () => idB);

    await expect(credentialA.headers("GET", "/", A)).resolves.toBeDefined();
    await expect(credentialA.headers("GET", "/", POD_SESSION)).resolves.toBeDefined();

    await expect(credentialA.headers("GET", "/", B)).rejects.toThrow(
      "the broker credential cannot act for a different Codex thread"
    );

    await expect(credentialB.headers("GET", "/", B)).resolves.toBeDefined();

    await expect(credentialB.headers("GET", "/", POD_SESSION)).rejects.toThrow(
      "the broker credential cannot act for a different Codex thread"
    );

    idA = A;
    idB = POD_SESSION;

    await expect(credentialA.headers("GET", "/", POD_SESSION)).rejects.toThrow(
      "the broker credential cannot act for a different Codex thread"
    );

    await expect(credentialA.headers("GET", "/", A)).resolves.toBeDefined();

    await expect(credentialB.headers("GET", "/", POD_SESSION)).resolves.toBeDefined();

    await expect(credentialB.headers("GET", "/", B)).resolves.toBeDefined();

    await expect(credentialB.headers("GET", "/", A)).rejects.toThrow(
      "the broker credential cannot act for a different Codex thread"
    );
  });

  test("headers pass the bound thread, not the acting session, to the underlying credential", async () => {
    const base = stubCredential();
    const credential = bindCodexCredential(base, A, () => POD_SESSION);

    const headers = await credential.headers("GET", "/", POD_SESSION);
    expect(headers).toEqual({ Authorization: `Bearer stub-for-${A}` });
  });

  test("empty or whitespace acting values are accepted", async () => {
    const base = stubCredential();
    const credential = bindCodexCredential(base, A);

    await expect(credential.headers("GET", "/", "")).resolves.toBeDefined();
    await expect(credential.headers("GET", "/", "  ")).resolves.toBeDefined();
    await expect(credential.headers("GET", "/", undefined)).resolves.toBeDefined();
  });

  test("stale delegates to the underlying credential with the bound thread", () => {
    let staledWith: string | undefined;
    const base: RequestCredential = {
      ...stubCredential(),
      stale(session) {
        staledWith = session;
      },
    };
    const credential = bindCodexCredential(base, A);

    credential.stale?.("anything-ignored", {});
    expect(staledWith).toBe(A);
  });

  test("allowAnonymousFallback is always false on the bound credential", () => {
    const base = stubCredential();
    const credential = bindCodexCredential(base, A);
    expect(credential.allowAnonymousFallback).toBe(false);
  });
});
