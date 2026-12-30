import type { DispatchReadingSurface } from "@legion/contracts";
import { mentionDrawn } from "@legion/contracts/dispatch-mentions";
import {
  type ComponentPropsWithRef,
  type ReactElement,
  type ReactNode,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useState,
} from "react";

import type { DisplayTree } from "../../api/types";
import { agentTimestampDisplay } from "./agent-timestamps";
import { registerBodyReferences } from "./copy-references";
import {
  citedReferences,
  type MarkdownHeadline,
  type ReferenceName,
  type ReferenceNameLookup,
  type ReferenceNaming,
  useMarkdownHeadline,
} from "./markdown-engine";
import { isPartyRoute } from "./party-references";
import { citesPost } from "./post-citation";
import { useProjectKeys } from "./project-keys";
import { ReferenceHostIs } from "./reference-host";
import { type KnownReferences, useKnownReferences } from "./reference-names";
import {
  questionReferences,
  type ReferenceTarget,
  useQuestionMap,
  useReferenceLabel,
  useReferenceTarget,
} from "./reference-target";
import { RecordIssue } from "./role-holders";
import { type DispatchReferenceRoute, parseNodeReference, shortForm } from "./routes";
import type { TaskCommentScope } from "./task-comments";
import { isSessionMessage, type TextSource } from "./text-references";

const NO_NAMES: ReadonlyMap<string, ReferenceName> = new Map();

const NO_ADDRESSES: readonly string[] = [];

const NAMELESS: ReferenceName = { mention: undefined, name: undefined, pointer: undefined };

function referenceAnswer(
  route: DispatchReferenceRoute,
  { answered, deleted, known, missing, refused, status }: ReferenceTarget,
  title: string | undefined,
  pointer: string | undefined
): ReferenceName | undefined {
  if (missing) {
    return NAMELESS;
  }
  if (title === undefined && pointer === undefined && !known) {
    return answered || refused || deleted !== null ? NAMELESS : undefined;
  }
  return {
    mention: isPartyRoute(route) ? mentionDrawn({ known, title }, shortForm(route)) : undefined,
    name: title,
    pointer,
    ...(status === undefined ? {} : { status }),
  };
}

type NameReport = (address: string, name: ReferenceName | undefined) => void;

function OwnNameRead({
  address,
  onName,
  route,
}: {
  address: string;
  onName: NameReport;
  route: DispatchReferenceRoute;
}): ReactNode {
  const target = useReferenceTarget(route, { text: false });
  const { text: title } = useReferenceLabel(route, target, true);
  const { text: titled } = useReferenceLabel(route, target, false);
  const answer = referenceAnswer(route, target, title, titled);
  const name = answer?.name;
  const pointer = answer?.pointer;
  const mention = answer?.mention;
  const answeredStatus = answer?.status;
  const answered = answer !== undefined;
  useEffect(() => {
    onName(
      address,
      answered
        ? {
            mention,
            name,
            pointer,
            ...(answeredStatus === undefined ? {} : { status: answeredStatus }),
          }
        : undefined
    );
  }, [address, answered, answeredStatus, mention, name, onName, pointer]);
  return null;
}

function publishedAnswer(
  address: string,
  route: DispatchReferenceRoute,
  known: KnownReferences
): ReferenceName | null | undefined {
  if (isPartyRoute(route)) return undefined;
  const name = known.names.get(address);
  if (name !== undefined) {
    const status = known.statuses.get(address);
    return {
      mention: undefined,
      name,
      pointer: citesPost(route) ? known.pointers.get(address) : name,
      ...(status === undefined ? {} : { status }),
    };
  }
  if (known.unnamed.has(address)) return undefined;
  return known.ambiguous.has(address) || known.gone.has(address) || known.asked.has(address)
    ? null
    : undefined;
}

export type SeededNames = ReadonlyMap<string, ReferenceName | null>;

function pageAnswer(
  address: string,
  route: DispatchReferenceRoute,
  known: KnownReferences,
  seed: SeededNames | undefined
): ReferenceName | null | undefined {
  const published = publishedAnswer(address, route, known);
  return published === undefined ? seed?.get(address) : published;
}

interface NameLookup {
  readonly known: KnownReferences;
  readonly names: ReferenceNameLookup;
  readonly onName: NameReport;
  readonly seed: SeededNames | undefined;
}

function useNameLookup(seed?: SeededNames): NameLookup {
  const known = useKnownReferences();
  const [read, setRead] = useState<ReadonlyMap<string, ReferenceName>>(NO_NAMES);
  const onName = useCallback<NameReport>((address, name) => {
    setRead((current) => {
      const now = current.get(address);
      if (
        now?.name === name?.name &&
        now?.pointer === name?.pointer &&
        now?.mention === name?.mention &&
        now?.status === name?.status &&
        current.has(address) === (name !== undefined)
      ) {
        return current;
      }
      const next = new Map(current);
      if (name === undefined) {
        next.delete(address);
      } else {
        next.set(address, name);
      }
      return next;
    });
  }, []);
  const names = useMemo<ReferenceNameLookup>(() => {
    const published = new Map<string, ReferenceName | null | undefined>();
    return {
      get: (reference) => {
        if (!published.has(reference)) {
          const route = parseNodeReference(reference);
          published.set(
            reference,
            route === undefined ? undefined : pageAnswer(reference, route, known, seed)
          );
        }
        const answer = published.get(reference);
        return answer === undefined ? read.get(reference) : (answer ?? undefined);
      },
    };
  }, [known, read, seed]);
  return { known, names, onName, seed };
}

interface OwnNameReadsProps {
  readonly issue: string | undefined;
  readonly onName: NameReport;
  readonly unread: string;
}

function OwnNameReads({ issue, onName, unread }: OwnNameReadsProps): ReactNode {
  return (
    <ReferenceHostIs host="plain">
      <RecordIssue.Provider value={issue}>
        {(unread === "" ? [] : unread.split("\n")).map((address) => {
          const route = parseNodeReference(address);
          return route === undefined ? null : (
            <OwnNameRead address={address} key={address} onName={onName} route={route} />
          );
        })}
      </RecordIssue.Provider>
    </ReferenceHostIs>
  );
}

export type PlainHeadlineReads = ReactElement<OwnNameReadsProps, typeof OwnNameReads>;

function useOwnNameReads(
  addresses: readonly string[],
  issue: string | undefined,
  { known, onName, seed }: NameLookup
): PlainHeadlineReads {
  const addressKey = addresses.join("\n");
  const unread = useMemo(() => {
    const own = new Set<string>();
    for (const address of addressKey === "" ? [] : addressKey.split("\n")) {
      const route = parseNodeReference(address);
      if (route !== undefined && pageAnswer(address, route, known, seed) === undefined) {
        own.add(address);
      }
    }
    return [...own].join("\n");
  }, [addressKey, known, seed]);
  return useMemo(
    () => <OwnNameReads issue={issue} onName={onName} unread={unread} />,
    [issue, onName, unread]
  );
}

export function useReferenceNames(
  addresses: readonly string[],
  issue: string | undefined
): { names: ReferenceNameLookup; reads: PlainHeadlineReads } {
  const lookup = useNameLookup();
  const reads = useOwnNameReads(addresses, issue, lookup);
  return { names: lookup.names, reads };
}

export interface PlainHeadlineOptions {
  readonly firstLine?: boolean;
  readonly issue?: string | undefined;
  readonly max?: number;
  readonly names?: SeededNames;
  readonly source?: TextSource;
  readonly surface?: DispatchReadingSurface;
  readonly taskComments: TaskCommentScope;
}

export function usePlainHeadline(
  tree: DisplayTree | undefined,
  markdown: string | undefined,
  {
    firstLine = false,
    issue,
    max = Number.POSITIVE_INFINITY,
    names: seed,
    source,
    taskComments,
  }: PlainHeadlineOptions
): { reads: PlainHeadlineReads; text: MarkdownHeadline | undefined } {
  const lookup = useNameLookup(seed);
  const [asksQuestions, setAsksQuestions] = useState(false);
  const questionMap = useQuestionMap(source, asksQuestions).answer;
  const questions = useMemo(() => questionReferences(questionMap), [questionMap]);
  const cited = useMemo(
    () =>
      markdown === undefined
        ? undefined
        : citedReferences(markdown, questions, { wholeText: true }),
    [markdown, questions]
  );
  const projects = useProjectKeys();
  const names = lookup.names;
  const naming = useMemo<ReferenceNaming>(
    () => ({ cited, names, projects, questions }),
    [cited, names, projects, questions]
  );
  const text = useMarkdownHeadline(
    tree,
    max,
    taskComments,
    markdown,
    naming,
    firstLine,
    isSessionMessage(source)
  );
  const holdsQuestions = text?.questions === true;
  useLayoutEffect(() => {
    if (holdsQuestions) setAsksQuestions(true);
  }, [holdsQuestions]);
  const reads = useOwnNameReads(text?.addresses ?? NO_ADDRESSES, source?.issue ?? issue, lookup);
  return { reads, text };
}

function registerHeadlineCopy(root: HTMLSpanElement | null): (() => void) | undefined {
  return root === null ? undefined : registerBodyReferences(root, [], true);
}

function* headlineTimestamps(line: string, headline: MarkdownHeadline | undefined) {
  for (const timestamp of headline?.timestamps ?? []) {
    if (line.slice(timestamp.start, timestamp.end) !== timestamp.literal) break;
    yield timestamp;
  }
}

export function plainHeadlineText(headline: MarkdownHeadline | undefined): string | undefined {
  if (headline === undefined) return undefined;
  const line = headline.text;
  let text = "";
  let previous = 0;
  for (const timestamp of headlineTimestamps(line, headline)) {
    text += line.slice(previous, timestamp.start) + agentTimestampDisplay(timestamp).text;
    previous = timestamp.end;
  }
  return text + line.slice(previous);
}

export type RenderedPlainHeadline =
  | string
  | ReactElement<ComponentPropsWithRef<"span">, "span">
  | undefined;

export function renderPlainHeadline(
  line: string | undefined,
  headline: MarkdownHeadline | undefined
): RenderedPlainHeadline {
  if (line === undefined || headline?.timestamps === undefined) return line;
  const parts: ReactNode[] = [];
  let previous = 0;
  for (const timestamp of headlineTimestamps(line, headline)) {
    const { start, end } = timestamp;
    const { attributes, text } = agentTimestampDisplay(timestamp);
    parts.push(
      line.slice(previous, start),
      <time key={start} {...attributes}>
        {text}
      </time>
    );
    previous = end;
  }
  return previous === 0 ? (
    line
  ) : (
    <span ref={registerHeadlineCopy}>
      {parts}
      {line.slice(previous)}
    </span>
  );
}

export function PlainText({
  children,
  markdown,
  max = Number.POSITIVE_INFINITY,
  names,
  source,
  surface,
  taskComments,
  tree,
}: {
  children: (text: string | undefined, headline: MarkdownHeadline | undefined) => ReactNode;
  markdown: string | undefined;
  max?: number;
  names?: SeededNames;
  source?: TextSource;
  surface?: DispatchReadingSurface;
  taskComments: TaskCommentScope;
  tree?: DisplayTree;
}): ReactNode {
  const { reads, text } = usePlainHeadline(tree, markdown, {
    max,
    names,
    source,
    surface,
    taskComments,
  });
  return (
    <>
      {reads}
      {children(text?.text, text)}
    </>
  );
}
