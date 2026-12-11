import { createIssueArtifact, uploadIssueFile } from "../../api";
import { ONE_PIXEL_PNG } from "../../one-pixel-png";

export const DOCUMENT_RESOURCES = 704;
export const DOCUMENT_PAGE_SIZE = 20;

/** The collection contains documents, images and byte files; each has its own identity. */
export async function seedDocuments(key: string, existingResources = 1) {
  const resources = [];
  for (let index = existingResources; index < DOCUMENT_RESOURCES; index += 1) {
    const label = `cedar-resource-${String(index + 1).padStart(4, "0")}`;
    const created =
      index % 3 === 0
        ? await uploadIssueFile(key, {
            bytes: new Uint8Array(Buffer.from(ONE_PIXEL_PNG, "base64")),
            contentType: "image/png",
            name: `${label}.png`,
          })
        : index % 3 === 1
          ? await uploadIssueFile(key, {
              bytes: new TextEncoder().encode(`Synthetic bytes ${index + 1}\n`),
              contentType: "application/octet-stream",
              name: `${label}.bin`,
            })
          : await createIssueArtifact(key, {
              content: `# Cedar ${index + 1}\n\nSynthetic document words.\n`,
              name: `${label}.md`,
            });
    resources.push(created.artifact);
  }
  return {
    existingResources,
    key,
    pageSize: DOCUMENT_PAGE_SIZE,
    remaining: DOCUMENT_RESOURCES - DOCUMENT_PAGE_SIZE,
    resources,
    total: DOCUMENT_RESOURCES,
  };
}
