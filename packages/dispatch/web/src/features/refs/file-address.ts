import type { ProseMirrorNode } from "@legion/proof-editor/display";

import { dispatchOrigins } from "../../api/origins";
import { artifactVersionUrl } from "../artifacts/version-address";
import { decodedSegment, documentRouteOf, parseIssuePath } from "./page-routes";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  parseAgentArtifactPath,
  parseNodeReference,
  referenceHref,
} from "./routes";

const ADDRESS = /^(?:\/|https?:\/\/)/iu;
const BY_ID = /^\/api\/v[12]\/artifacts\/([^/]+)\/versions\/([1-9]\d*)$/u;
const BY_SLUG =
  /^\/api\/v1\/(issues|projects|agents)\/([^/]+)\/artifacts\/([^/]+)\/versions\/([1-9]\d*)$/u;

export interface FileAtVersion {
  readonly downloads?: { readonly route: DispatchReferenceRoute; readonly version: number };
  readonly link: string;
  readonly picture: string;
}

function routeBySlug(
  owners: string,
  owner: string,
  slug: string,
  version: string
): DispatchReferenceRoute | undefined {
  switch (owners) {
    case "issues":
      return parseIssuePath(`/issues/${owner}/artifacts/${slug}`, `?v=${version}`);
    case "projects":
      return documentRouteOf(`/projects/${owner}/documents/${slug}`, `?version=${version}`);
    default:
      return parseAgentArtifactPath(`/agents/${owner}/artifacts/${slug}`, `?v=${version}`);
  }
}

export function fileAtVersion(address: string): FileAtVersion | undefined {
  const here = window.location.href;
  if (!ADDRESS.test(address) || !URL.canParse(address, here)) return undefined;
  const { hash, origin, pathname, searchParams } = new URL(address, here);
  if (!dispatchOrigins().includes(origin)) return undefined;
  const download = searchParams.get("download") === "true";

  const byID = BY_ID.exec(pathname);
  if (byID !== null) {
    const id = decodedSegment(byID[1] ?? "");
    if (id === undefined) return undefined;
    const file = `${artifactVersionUrl(id, Number(byID[2]), { download })}${hash}`;
    return { link: file, picture: file };
  }

  const bySlug = BY_SLUG.exec(pathname);
  if (bySlug === null) return undefined;
  const [, owners = "", owner = "", slug = "", version = ""] = bySlug;
  const route = routeBySlug(owners, owner, slug, version);
  const page = route === undefined ? undefined : referenceHref(route);
  if (route === undefined || page === undefined) return undefined;
  const reference = buildDispatchReference(route);
  return {
    ...(download ? { downloads: { route, version: Number(version) } } : {}),
    link: `${page}${hash}`,
    picture: parseNodeReference(reference) === undefined ? address : reference,
  };
}

export function withLivingPicture(image: ProseMirrorNode): ProseMirrorNode {
  const src = fileAtVersion(String(image.attrs.src ?? ""))?.picture;
  return src === undefined ? image : image.type.create({ ...image.attrs, src }, null, image.marks);
}
