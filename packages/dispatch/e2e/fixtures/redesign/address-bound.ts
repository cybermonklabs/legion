import { createIssueArtifact } from "../../api";

export const ADDRESS_BOUND = 1_024;
export const OVER_ADDRESS_BOUND = 1_025;
export const ARTIFACT_KEY_BOUND = 2_692;

/** ASCII makes character lengths and UTF-8 byte lengths equal at these storage boundaries. */
export function addressAtBytes(key: string, bytes: number): string {
  const prefix = `dispatch://${key}/artifact/`;
  if (prefix.length >= bytes) throw new Error("issue address leaves no room for an artifact key");
  return `${prefix}${"a".repeat(bytes - prefix.length)}`;
}

export function addressBounds(key: string) {
  return {
    at: addressAtBytes(key, ADDRESS_BOUND),
    over: addressAtBytes(key, OVER_ADDRESS_BOUND),
    // The bound covers the whole reference key, including its owner and separator.
    longArtifactKey: "b".repeat(ARTIFACT_KEY_BOUND - key.length - 1),
  };
}

export async function seedAddressBounds(key: string) {
  const shape = addressBounds(key);
  const resources = [];
  for (const address of [shape.at, shape.over]) {
    const slug = address.slice(address.lastIndexOf("/") + 1);
    resources.push(
      (await createIssueArtifact(key, { content: "Synthetic boundary words.\n", name: slug }))
        .artifact
    );
  }
  const longKeyResource = await createIssueArtifact(key, {
    content: "Synthetic long-key resource.\n",
    name: shape.longArtifactKey,
  });
  return { ...shape, key, longKeyResource: longKeyResource.artifact, resources };
}
