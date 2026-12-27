import { mock } from "bun:test";
import path from "node:path";
import * as contracts from "@legion/contracts";
import * as native from "@legion/contracts/envoy-native";

export const ENVOY_NATIVE_CODEC_SWAP = "ENVOY_NATIVE_CODEC_SWAP";
export type NamedCodecSwap =
  | "CatchupContextCreation"
  | "frames.json#mailbox_predecessors"
  | "role-claim.json#answers";
export const CODEC_SWAP_PRELOAD = path.join(import.meta.dir, "codec-swap-preload.ts");

// Independent test expectations must keep the real codec, or a private library copy could be
// caught by changing the expectation rather than the library's path.
function fromLibrary(stack: string | undefined): boolean {
  return stack !== undefined && /[\\/]src[\\/]native[\\/]/.test(stack);
}

const swap = process.env[ENVOY_NATIVE_CODEC_SWAP];

if (swap === "CatchupContextCreation") {
  const realNative = { ...native };
  const wrapEncode = <T extends typeof native.encodeCatchup>(realEncode: T): T =>
    ((type, value) => {
      const encoded = realEncode(type, value);
      if (type === "CatchupContextCreation" && fromLibrary(new Error().stack)) {
        return encoded.replace('"create":', '"swapped_create":');
      }
      return encoded;
    }) as T;
  mock.module("@legion/contracts/envoy-native", () => ({
    ...realNative,
    encodeCatchup: wrapEncode(realNative.encodeCatchup),
  }));
} else if (swap === "frames.json#mailbox_predecessors") {
  const realNative = { ...native };
  const wrapParse = <T extends typeof native.parseMailboxPredecessor>(realParse: T): T =>
    ((value) => {
      const parsed = realParse(value);
      if (parsed === undefined && fromLibrary(new Error().stack)) {
        return { seq: 1n, unixMs: 0n };
      }
      return parsed;
    }) as T;
  mock.module("@legion/contracts/envoy-native", () => ({
    ...realNative,
    parseMailboxPredecessor: wrapParse(realNative.parseMailboxPredecessor),
  }));
} else if (swap === "role-claim.json#answers") {
  const realContracts = { ...contracts };
  const wrapDecode = <T extends typeof contracts.decodeRoleClaimAnswer>(realDecode: T): T =>
    ((body) => {
      if (!fromLibrary(new Error().stack)) return realDecode(body);
      const text = typeof body === "string" ? body : new TextDecoder().decode(body);
      const { outcome: _, swapped_outcome: outcome, ...rest } = JSON.parse(text);
      return realDecode(JSON.stringify({ ...rest, outcome }));
    }) as T;
  mock.module("@legion/contracts", () => ({
    ...realContracts,
    decodeRoleClaimAnswer: wrapDecode(realContracts.decodeRoleClaimAnswer),
  }));
}
