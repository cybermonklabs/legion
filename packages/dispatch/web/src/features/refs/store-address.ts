import { MAX_BLOCK_ID_BYTES } from "@legion/contracts/dispatch-block-ref";
import { hasControlCharacter } from "@legion/contracts/dispatch-href";
import { referenceTargetFits, utf8Bytes } from "@legion/contracts/dispatch-text-rules";

import { artifactSlugPattern } from "./artifact-slug";
import { blockFragment, parseBlockReference } from "./block-reference";

const STORE_ADDRESS = {
  uuidKinds: ["interaction", "lens", "risk", "constraint", "requirement", "check", "result"],
  slugKind: "lens_kind",
  blockKind: "lens",
} as const;

const storeUuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/;

const storeSlug = new RegExp(`^${artifactSlugPattern}$`);

function isStoreId(kind: string, id: string): boolean {
  if ((STORE_ADDRESS.uuidKinds as readonly string[]).includes(kind)) {
    return storeUuid.test(id);
  }
  return kind === STORE_ADDRESS.slugKind && storeSlug.test(id);
}

export function storeAddressReference(value: string): string | undefined {
  if (!value.startsWith("dispatch://") || hasControlCharacter(value)) {
    return undefined;
  }
  const rest = value.slice("dispatch://".length);
  const hash = rest.indexOf("#");
  const address = hash === -1 ? rest : rest.slice(0, hash);
  const slash = address.indexOf("/");
  if (slash === -1) {
    return undefined;
  }
  const kind = address.slice(0, slash);
  const id = address.slice(slash + 1);
  if (!isStoreId(kind, id)) {
    return undefined;
  }
  if (hash === -1) {
    return referenceTargetFits(id) ? `dispatch://${kind}/${id}` : undefined;
  }
  if (kind !== STORE_ADDRESS.blockKind) {
    return undefined;
  }
  const target = parseBlockReference(address, rest.slice(hash + 1));
  if (
    target === undefined ||
    target.pin !== undefined ||
    utf8Bytes(target.block) > MAX_BLOCK_ID_BYTES ||
    !referenceTargetFits(`${kind}/${id}#${target.block}`)
  ) {
    return undefined;
  }
  return `dispatch://${kind}/${id}${blockFragment(target.block)}`;
}
