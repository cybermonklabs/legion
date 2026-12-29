import type { DispatchReadingSurface } from "@legion/contracts";
import { parseGitHubAddress } from "@legion/contracts/github-addresses";
import { referenceSpans, trimReference } from "@legion/contracts/reference-spans";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useContext, useMemo } from "react";
import { acceptGitHubPull, expectedGitHubPullFor, useGitHubRecovery } from "../../api/github-recovery";
import { dispatchOrigins } from "../../api/origins";
import { GITHUB, readGitHubQuery } from "../../api/queries";
import { cardHoverBorder } from "../../theme/classes";
import {
  borderDefault,
  linkText,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
  textSecondaryOnSurface,
} from "../../theme/shell-classes";
import { MarkdownPreview } from "./MarkdownPreview";
import { DeletedBody, EditedMark } from "./PostMarks";
import { ReferenceHostIs } from "./reference-host";
import { ReferenceReadsHeld } from "./reference-reads-held";
import { useReferenceHref, useReferenceTarget } from "./reference-target";
import { buildDispatchReference, type DispatchReferenceRoute, referenceHref } from "./routes";
import { targetTextIsWhole } from "./target-text-extent";
import { WHOLE_TEXT } from "./task-comments";
import {
  readTextReferences,
  type TextReading,
  type TextReference,
  type TextSource,
} from "./text-references";
import { useTextReferences } from "./useTextReferences";

interface UnfurlProps {
  body: string;
  source?: TextSource;
  surface?: DispatchReadingSurface;
}

interface GitHubIssue {
  body?: string | null;
  state?: string;
  pull_request?: { merged_at?: string | null };
  title?: string;
}

const CARD_BODY_CLASS = `mt-1 ${textSecondaryOnSurface}`;

function cardRecord(
  route: DispatchReferenceRoute,
  questionDocument: string | null | undefined
): TextSource | undefined {
  if (route.kind === "ask" || route.kind === "comment" || route.kind === "message") {
    return { document: questionDocument, id: route.id, issue: route.key, kind: route.kind };
  }
  if (route.kind === "document" && route.item !== undefined) {
    return {
      document: questionDocument,
      id: route.item.id,
      issue: undefined,
      kind: route.item.kind,
    };
  }
  return undefined;
}

interface DispatchCard {
  readonly reference: string;
  readonly route: DispatchReferenceRoute;
  readonly text: string;
}

interface GitHubReference {
  readonly href: string;
  readonly path: string;
}

type ReferenceCard =
  | { readonly dispatch: DispatchCard; readonly github?: undefined }
  | { readonly dispatch?: undefined; readonly github: GitHubReference };

function DispatchUnfurl({ card }: { card: DispatchCard }): ReactNode {
  const { title, deleted, description, descriptionTree, edited, questionDocument } =
    useReferenceTarget(card.route, { text: true });
  const href = useReferenceHref(card.route);

  return (
    <ReferenceHostIs host="control">
      <a
        className={`block rounded-lg border px-3 py-2 text-sm ${surfaceMutedBg} ${borderDefault} ${cardHoverBorder}`}
        href={href}
      >
        {deleted === null ? (
          <>
            <span className={`block font-medium ${linkText}`}>
              {}
              {title ?? card.text}
              <EditedMark at={edited} className={`font-normal ${textMutedOnSurfaceMuted}`} />
            </span>
            {description === undefined ? null : (
              <MarkdownPreview
                taskComments={WHOLE_TEXT}
                className={CARD_BODY_CLASS}
                lines={2}
                markdown={description}
                source={cardRecord(card.route, questionDocument)}
                surface="dispatch-reference-card"
                tree={descriptionTree}
                wholeText={targetTextIsWhole(card.route)}
              />
            )}
          </>
        ) : (
          <DeletedBody className="block font-medium" deleted={deleted} />
        )}
      </a>
    </ReferenceHostIs>
  );
}

function GitHubUnfurl({ href, path }: { href: string; path: string }): ReactNode {
  const client = useQueryClient();
  const queryKey = ["github", path] as const;
  const issue = useQuery({
    ...GITHUB,
    queryKey,
    queryFn: async (context) => {
      const response = await readGitHubQuery(context, path);
      const body = (await response.json()) as GitHubIssue;
      const state = body.pull_request?.merged_at ? "merged" : body.state;
      const kept = response.headers.has("Age");
      if (state !== undefined && !kept) {
        acceptGitHubPull(context.client, context.queryKey, { state });
      }
      return { ...body, kept, state };
    },
    retry: false,
  });
  const expected = expectedGitHubPullFor(client, queryKey)?.pending.state;
  const state = issue.data?.state;
  useGitHubRecovery(
    path,
    true,
    issue,
    issue.data?.kept === true || (state !== undefined && expected !== undefined && state !== expected)
  );
  return (
    <ReferenceHostIs host="control">
      <a
        className={`block rounded-lg border px-3 py-2 text-sm ${surfaceMutedBg} ${borderDefault} ${cardHoverBorder}`}
        href={href}
        rel="noreferrer"
        target="_blank"
      >
        <span className={`block font-medium ${linkText}`}>{issue.data?.title ?? href}</span>
        {issue.data?.body === undefined ||
        issue.data.body === null ||
        issue.data.body.trim() === "" ? null : (
          <MarkdownPreview
            taskComments={WHOLE_TEXT}
            className={CARD_BODY_CLASS}
            lines={2}
            markdown={issue.data.body}
            surface="github-reference-card"
            wholeText
          />
        )}
      </a>
    </ReferenceHostIs>
  );
}

interface ReferenceWord {
  readonly start: number;
  readonly end: number;
  readonly reference?: TextReference;
  readonly github?: GitHubReference;
}

const whitespaceOnly = /^\s*$/;

const trailingRun = /\S*/y;

function referenceWords(body: string, references: readonly TextReference[]): ReferenceWord[] {
  const words: ReferenceWord[] = references.map((reference) => ({
    end: reference.end,
    reference,
    start: reference.start,
  }));
  for (const span of referenceSpans(body, "http")) {
    const address = parseGitHubAddress(span.value);
    if (address !== undefined) {
      words.push({
        end: span.start + span.value.length,
        github: {
          href: span.value,
          path: `/repos/${address.owner}/${address.name}/issues/${address.number}`,
        },
        start: span.start,
      });
    }
  }
  words.sort((one, other) => one.start - other.start);
  return words;
}

function trimmedTail(body: string, word: ReferenceWord): string | undefined {
  trailingRun.lastIndex = word.end;
  const tail = trailingRun.exec(body)?.[0] ?? "";
  if (tail === "") {
    return "";
  }
  const written = body.slice(word.start, word.end);
  return trimReference(written + tail) === written ? tail : undefined;
}

function soleReference(body: string, words: readonly ReferenceWord[]): ReferenceWord | undefined {
  const [word] = words;
  if (word === undefined || words.length !== 1 || !whitespaceOnly.test(body.slice(0, word.start))) {
    return undefined;
  }
  const tail = trimmedTail(body, word);
  return tail !== undefined && whitespaceOnly.test(body.slice(word.end + tail.length))
    ? word
    : undefined;
}

function referenceCard(
  body: string,
  references: readonly TextReference[]
): ReferenceCard | undefined {
  const word = soleReference(body, referenceWords(body, references));
  if (word === undefined) {
    return undefined;
  }
  if (word.github !== undefined) {
    return { github: word.github };
  }
  const found = word.reference;
  if (found === undefined || found.unresolved || found.route === undefined || found.inCode) {
    return undefined;
  }
  if (referenceHref(found.route) === undefined) {
    return undefined;
  }
  return {
    dispatch: {
      reference: buildDispatchReference(found.route),
      route: found.route,
      text: found.text,
    },
  };
}

export function UnfurlRead({
  body,
  reading,
  written,
}: {
  body: string;
  reading: TextReading;
  surface?: DispatchReadingSurface;
  written: TextReading;
}): ReactNode {
  const held = useContext(ReferenceReadsHeld);
  const shaped = useMemo(
    () => soleReference(body, referenceWords(body, written.references)) !== undefined,
    [body, written]
  );
  const card = useMemo(
    () => (shaped && !held ? referenceCard(body, reading.references) : undefined),
    [body, held, reading, shaped]
  );

  if (card === undefined) {
    return null;
  }
  return (
    <section aria-label="References" className="mt-3 space-y-2">
      {card.dispatch === undefined ? (
        <GitHubUnfurl href={card.github.href} path={card.github.path} />
      ) : (
        <DispatchUnfurl card={card.dispatch} />
      )}
    </section>
  );
}

export function Unfurl({ body, source, surface }: UnfurlProps): ReactNode {
  const origins = dispatchOrigins();
  const written = useMemo(
    () => readTextReferences(body, { origins }, { wholeText: true }),
    [body, origins]
  );
  const shaped = useMemo(
    () => soleReference(body, referenceWords(body, written.references)) !== undefined,
    [body, written]
  );
  const { reading } = useTextReferences(shaped ? body : "", source, { wholeText: true });
  return <UnfurlRead body={body} reading={reading} surface={surface} written={written} />;
}
