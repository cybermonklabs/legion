import { createNamedVersion, editArtifact, getArtifact } from "../../api";

export const DOCUMENT_VERSIONS = 782;
export const VERSION_PAGE_SIZE = 20;

/** 782 stored versions, including named versions on both sides of the first-page boundary. */
export async function seedVersions(artifact: string) {
  const initial = await getArtifact(artifact);
  const versions = [];
  for (let index = initial.versions?.length ?? 1; index < DOCUMENT_VERSIONS; index += 1) {
    await editArtifact(artifact, {
      ops: [{ after: "end", markdown: `\nCedar version ${index + 1}.\n`, op: "insert" }],
    });
    versions.push(await createNamedVersion(artifact, `Synthetic version ${index + 1}`));
  }
  return {
    artifact,
    pageSize: VERSION_PAGE_SIZE,
    remaining: DOCUMENT_VERSIONS - VERSION_PAGE_SIZE,
    total: DOCUMENT_VERSIONS,
    versions,
  };
}
