import {
  DISPATCH_DASHBOARD_PAGES,
  decodeBlockId,
  encodeBlockId,
  isSessionId,
  itemFromSearch,
} from "@legion/contracts";
import { isCleanUrl } from "@legion/contracts/log-text";

const issueTabReferences = new Map<string, string>([
  ...DISPATCH_DASHBOARD_PAGES.tabs.map(({ page, reference }) => [page, reference] as const),
  ["log", "log"],
]);

const issuePagePattern = new RegExp(
  `^/issues/([A-Z][A-Z0-9]{1,9}-[1-9][0-9]*)(?:/(spec|decisions|${[...issueTabReferences.keys()].join("|")})|/(?:${DISPATCH_DASHBOARD_PAGES.document_segments.join("|")})/([^/]+)|/asks/([^/]+)|/comments/([^/]+)|/messages/([^/]+))?/?$`
);

export function dispatchRefFromUrl(value: string, serverUrl: string): string | undefined {
  let url: URL;
  let origin: string;
  try {
    url = new URL(value);
    origin = new URL(serverUrl).origin;
  } catch {
    return undefined;
  }
  if (url.origin !== origin) return undefined;
  const versionOf = (name: string): string => {
    const value = url.searchParams.get(name);
    return value !== null && /^[1-9][0-9]*$/.test(value) ? `@v${value}` : "";
  };
  const blockOf = (versionName?: string): string => {
    const id = url.hash.startsWith("#b-") ? decodeBlockId(url.hash.slice(3)) : undefined;
    return id === undefined || (versionName !== undefined && url.searchParams.get(versionName))
      ? ""
      : `#b-${encodeBlockId(id)}`;
  };
  const issuePage = url.pathname.match(issuePagePattern);
  if (issuePage) {
    const [, key = "", page, artifact, ask, comment, message] = issuePage;
    const version = versionOf("v");
    if (page === "spec" || artifact !== undefined) {
      const item = itemFromSearch(url.search);
      if (item === null) return undefined;
      if (item !== undefined) return `dispatch://${key}/${item.kind}/${item.id}`;
    }
    if (page === "spec" && version !== "") return `dispatch://${key}/artifact/spec${version}`;
    if (page === "spec") return `dispatch://${key}/spec${blockOf("v")}`;
    if (page !== undefined) return `dispatch://${key}/${issueTabReferences.get(page) ?? page}`;
    if (artifact !== undefined) {
      const slug = decodeURIComponent(artifact);
      return `dispatch://${key}/artifact/${slug}${version}${blockOf("v")}`;
    }
    if (ask !== undefined) return `dispatch://${key}/ask/${ask}${blockOf()}`;
    if (comment !== undefined) return `dispatch://${key}/comment/${comment}${blockOf()}`;
    if (message !== undefined) return `dispatch://${key}/message/${message}${blockOf()}`;
    return `dispatch://${key}`;
  }
  const agentArtifactPage = url.pathname.match(/^\/agents\/([^/]+)\/artifacts\/([^/]+)\/?$/);
  if (agentArtifactPage) {
    const [, session, slug] = agentArtifactPage;
    const item = itemFromSearch(url.search);
    if (item === null || item?.kind === "comment") return undefined;
    try {
      const owner = `dispatch://agent/${decodeURIComponent(session ?? "")}`;
      if (item !== undefined) {
        return isSessionId(decodeURIComponent(session ?? ""))
          ? `${owner}/${item.kind}/${item.id}`
          : undefined;
      }
      return `${owner}/artifact/${decodeURIComponent(slug ?? "")}${versionOf("v")}`;
    } catch {
      return undefined;
    }
  }
  const documentPage = url.pathname.match(
    /^\/projects\/([A-Z][A-Z0-9]{1,9})\/documents\/([^/]+)\/?$/
  );
  if (!documentPage) return undefined;
  const [, project, slug] = documentPage;
  const decodedSlug = decodeURIComponent(slug ?? "");
  const document = `dispatch://${project}/artifact/${decodedSlug}`;
  const item = itemFromSearch(url.search);
  if (item === null) return undefined;
  return item === undefined
    ? `${document}${versionOf("version")}${blockOf("version")}`
    : `${document}/${item.kind}/${item.id}`;
}

export function linkBaseOf(base: string): string | undefined {
  return isCleanUrl(base) ? base : undefined;
}

const STAND_IN = "http://dispatch.invalid";

export function linkFor(href: string, linkBase: string | undefined): string {
  if (linkBase !== undefined) {
    try {
      return new URL(href, linkBase).toString();
    } catch {
      return href;
    }
  }
  let page: string;
  try {
    page = new URL(href, STAND_IN).toString();
  } catch {
    return href;
  }
  return dispatchRefFromUrl(page, STAND_IN) ?? href;
}
