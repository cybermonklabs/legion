import { mentionDrawn } from "@legion/contracts/dispatch-mentions";
import type {
  ReferenceTarget as EditorReferenceTarget,
  ReferenceCandidate,
  ReferenceTitles,
} from "@legion/proof-editor/reference-titles";

import { issueReferenceName } from "../refs/issue-reference-name";
import {
  buildDispatchReference,
  type DispatchReferenceRoute,
  issueOfRoute,
  parseNodeReference,
  referenceHref,
  shortForm,
} from "../refs/routes";
import { readTextReferences } from "../refs/text-references";

export interface ResolvedReference {
  readonly words: string;
  readonly reference: string;
  readonly route: DispatchReferenceRoute;
  readonly length: number | undefined;
  readonly mention: boolean;
  readonly address: boolean;
}

export interface ReferenceName {
  readonly title: string | undefined;
  readonly pointer: string | undefined;
  readonly status: string | undefined;
  readonly known: boolean;
}

export function drawnTitle(
  { address, mention, reference, route }: ResolvedReference,
  name: ReferenceName | undefined
): Pick<EditorReferenceTarget, "label" | "status" | "title"> | undefined {
  const title = name?.title;
  if (mention) {
    const drawn = name === undefined ? undefined : mentionDrawn(name, shortForm(route));
    return drawn === undefined ? undefined : { title: drawn };
  }
  const key = issueOfRoute(route);
  if (key !== undefined) {
    const status = name?.status;
    return title === undefined || status === undefined
      ? undefined
      : { label: issueReferenceName(key, status, title), status, title: key };
  }
  const drawn = address ? title : name?.pointer;
  if (drawn !== undefined) {
    return { title: drawn };
  }
  return name?.known === true ? { title: reference } : undefined;
}

/** The address as written, which can name a tab the stored reference drops. An address that writes
 *  an id short gives way to the stored reference, the only one that carries the whole id. */
function writtenOrWhole(address: string, reference: string): string {
  const written = parseNodeReference(address);
  return written !== undefined && buildDispatchReference(written) === reference
    ? address
    : reference;
}

export function drawnTarget(
  resolved: ResolvedReference,
  name: ReferenceName | undefined
): EditorReferenceTarget | undefined {
  const drawn = drawnTitle(resolved, name);
  const address = resolved.words.slice(0, resolved.length);
  const webAddress = resolved.address && /^https?:\/\//iu.test(address) ? address : undefined;
  const href =
    webAddress ??
    (resolved.address ? writtenOrWhole(address, resolved.reference) : resolved.reference);
  return drawn === undefined
    ? undefined
    : {
        ...drawn,
        href: resolved.route.kind === "person" ? undefined : href,
        length: resolved.length,
        path: webAddress ?? referenceHref(resolved.route),
        ...(webAddress === undefined ? {} : { reference: resolved.reference }),
      };
}

export function scanReferences(text: string): readonly ReferenceCandidate[] {
  return readTextReferences(text).references.map((reference) => ({
    end: reference.end,
    key: reference.text,
    start: reference.start,
  }));
}

export interface ReferenceSeed {
  readonly answer: (key: string) => EditorReferenceTarget | null | undefined;
  readonly titles: ReferenceTitles;
}
