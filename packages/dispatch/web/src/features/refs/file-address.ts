import type { ProseMirrorNode } from "@legion/proof-editor/display";

import { dispatchOrigins } from "../../api/origins";
import { artifactVersionUrl } from "../artifacts/version-address";
import {
  artifactRoute,
  decodedSegment,
  issueKeyPattern,
  projectDocumentRoute,
  projectKeyPattern,
} from "./page-routes";
import {
  agentArtifactRoute,
  buildDispatchReference,
  type DispatchReferenceRoute,
  parseNodeReference,
  referenceHref,
} from "./routes";

const ADDRESS = /^(?:\/|https?:\/\/)/iu;
const BY_ID = /^\/api\/v[12]\/artifacts\/([^/]+)\/versions\/0*([1-9]\d*)$/u;
const BY_SLUG = new RegExp(
  `^/api/v1/(?:issues/(${issueKeyPattern})|projects/(${projectKeyPattern})|agents/([^/]+))/artifacts/([^/]+)/versions/0*([1-9]\\d*)$`,
  "u"
);

export interface FileAtVersion {
  readonly downloads?: { readonly route: DispatchReferenceRoute; readonly version: number };
  readonly link: string;
  readonly picture: string;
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
  const [, issue, project, session = "", slug = "", version = ""] = bySlug;
  const route =
    issue !== undefined
      ? artifactRoute(issue, slug, version)
      : project !== undefined
        ? projectDocumentRoute(project, slug, version)
        : agentArtifactRoute(decodedSegment(session) ?? "", slug, version);
  const page = route === undefined ? undefined : referenceHref(route);
  if (route === undefined || page === undefined) return undefined;
  const reference = buildDispatchReference(route);
  return {
    ...(download ? { downloads: { route, version: Number(version) } } : {}),
    link: `${page}${hash}`,
    picture: parseNodeReference(reference) === undefined ? address : reference,
  };
}

export function writtenTarget(anchor: HTMLAnchorElement): string {
  const href = anchor.getAttribute("href") ?? "";
  const metadata = anchor.dataset.dispatchHref ?? anchor.dataset.dispatchRef ?? "";
  return /^(?:dispatch|https?):\/\//iu.test(href) ? href : metadata;
}

export function downloadsFile(anchor: HTMLAnchorElement): boolean {
  return fileAtVersion(writtenTarget(anchor))?.downloads !== undefined;
}

export function withDrawnAddress(image: ProseMirrorNode): ProseMirrorNode {
  const src = fileAtVersion(String(image.attrs.src ?? ""))?.picture;
  return src === undefined ? image : image.type.create({ ...image.attrs, src }, null, image.marks);
}
