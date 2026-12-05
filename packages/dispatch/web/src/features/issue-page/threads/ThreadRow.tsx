import { useQueries } from "@tanstack/react-query";
import { Fragment, type ReactNode, useMemo } from "react";
import { Link } from "react-router-dom";

import { api } from "../../../api/client";
import { GITHUB } from "../../../api/queries";
import type { Artifact } from "../../../api/types";
import { StatusGlyph } from "../../../components/StatusGlyph";
import { issueProject } from "../../../lib/issue-key";
import {
  dsLinkText,
  dsOrangeText,
  dsRedText,
  pageHairBorder,
  pageMarkBg,
  pageRowHoverBg,
} from "../../../theme/classes";
import { focusVisibleRing, pageInkText, pageMutedText } from "../../../theme/shell-classes";
import { AskAvatar } from "../../ask-body/ask-agent";
import { formatAskAge } from "../../inbox/ask-age";
import { useAgentText } from "../../refs/AgentName";
import {
  citedReferences,
  NO_REFERENCE_NAMING,
  useMarkdownHeadline,
} from "../../refs/markdown-engine";
import { useReferenceNames } from "../../refs/plain-text";
import { keyMayNameIssue, useProjectKeys } from "../../refs/project-keys";
import { questionReferences, useQuestionMap } from "../../refs/reference-target";
import { relativeTimeLabel } from "../../refs/relative-time";
import { issueOfRoute, shortForm } from "../../refs/routes";
import { useRelativeTimeTick } from "../../refs/Timestamp";
import { readTextReferences, textSourceOf } from "../../refs/text-references";
import type { OneLineBox } from "../one-line";
import { authorText, pageChrome } from "../page-structure";
import { THREADS_WORDS } from "../page-words";
import type { ThreadRecord } from "./thread-records";
import {
  cutRowLine,
  cutRowWords,
  type RowText,
  rowDocument,
  rowMeta,
  threadRow,
} from "./thread-row";

/** The open row's leading bar (content ROW-13). */
const CURRENT_BAR = "shadow-[inset_2px_0_0_var(--color-page-question)]";
const NO_ARTIFACTS: readonly Artifact[] = [];
const NO_ADDRESSES: readonly string[] = [];
/** The mark occupies one em, but is painted by the shared StatusGlyph, never by a font. */
const MARK = "\ufffc";
const JOIN = "\u00a0";
const GITHUB_REFERENCE =
  /(?:https:\/\/github\.com\/([^/\s]+)\/([^/\s]+)\/pull\/(\d+)|([\w.-]+)\/([\w.-]+)#(\d+))/gu;

/** Only U5's long tokens can break inside themselves. Short words keep normal word wrapping. */
function WrappingWords({ text }: { readonly text: string }): ReactNode {
  return text.split(/(\S{16,})/u).map((part, index) =>
    part.length >= 16 && !/\s/u.test(part) ? (
      // biome-ignore lint/suspicious/noArrayIndexKey: these are fixed positions in one text run.
      <span className="break-all" key={index}>
        {part}
      </span>
    ) : (
      part
    )
  );
}
/** Plain words use the shared Markdown projection and reference reader. Only the row's reference
 * form differs: mark and key alone for issues and pull requests (content U9). */
function FirstLine({
  box,
  issueKey,
  record,
  unread,
}: {
  readonly box: OneLineBox | undefined;
  readonly issueKey: string;
  readonly record: ThreadRecord;
  readonly unread: boolean;
}): ReactNode {
  const markdown = record.kind === "ask" ? record.root.question : record.root.body;
  const tree = record.kind === "ask" ? record.root.question_tree : record.root.body_tree;
  const sourceReading = useMemo(() => readTextReferences(markdown), [markdown]);
  const map = useQuestionMap(
    textSourceOf(record.kind, record.root.id, issueKey),
    sourceReading.needs.questions
  );
  const questions = useMemo(() => questionReferences(map), [map]);
  const projects = useProjectKeys();
  const naming = useMemo(
    () => ({
      cited: citedReferences(markdown, questions),
      names: NO_REFERENCE_NAMING.names,
      projects,
      questions,
    }),
    [markdown, projects, questions]
  );
  const projected = useMarkdownHeadline(tree, Number.POSITIVE_INFINITY, markdown, naming, true);
  const raw = projected?.text ?? "";
  const references = useMemo(() => {
    const candidates = readTextReferences(raw);
    const reading = readTextReferences(raw, {
      issues: candidates.needs.keys.filter((key) => keyMayNameIssue(key, projects)),
      questions,
    });
    const cited = new Set(projected?.addresses);
    return reading.references.filter(
      (reference) => reference.reference !== undefined && cited.has(reference.reference)
    );
  }, [projected?.addresses, projects, questions, raw]);
  const addresses = useMemo(() => {
    const own = new Set(projected?.addresses ?? NO_ADDRESSES);
    for (const reference of references) {
      const route = reference.route;
      if (route !== undefined && "key" in route) own.add(`dispatch://${route.key}`);
    }
    return [...own];
  }, [projected?.addresses, references]);
  const { names, reads } = useReferenceNames(addresses, issueKey);
  const github = useMemo(
    () =>
      [...raw.matchAll(GITHUB_REFERENCE)].map((match) => {
        const key = `${match[1] ?? match[4]}/${match[2] ?? match[5]}#${match[3] ?? match[6]}`;
        return {
          end: (match.index ?? 0) + match[0].length,
          href: `https://github.com/${key.replace("#", "/pull/")}`,
          key,
          start: match.index ?? 0,
        };
      }),
    [raw]
  );
  const pulls = useQueries({
    queries: github.map((reference) => ({
      ...GITHUB,
      queryKey: ["github-link", reference.href],
      queryFn: async (): Promise<{ state: string; merged?: boolean }> => {
        const [repository, number] = reference.key.split("#");
        return (await api.githubRest(`repos/${repository}/pulls/${number}`)).json();
      },
      retry: false,
    })),
  });
  const marks: string[] = [];
  let whole = "";
  let at = 0;
  const replacements = [
    ...references.map((reference) => {
      const route = reference.route;
      const answer = reference.reference === undefined ? undefined : names.get(reference.reference);
      if (route === undefined) return { ...reference, value: reference.text, status: undefined };
      if (!("key" in route))
        return { ...reference, value: answer?.name ?? reference.text, status: undefined };
      const key = route.key;
      const status = names.get(`dispatch://${key}`)?.status ?? answer?.status;
      const isIssue = issueOfRoute(route) !== undefined;
      const spec = route.kind === "spec" && route.block === undefined;
      const named = spec
        ? `${key} · ${THREADS_WORDS.row_spec}`
        : (answer?.name ?? shortForm(route));
      const value = isIssue ? key : named.startsWith(`${key} · `) ? named : `${key} · ${named}`;
      return { ...reference, status, value: value.replace(`${key} · `, `${key}${JOIN}·${JOIN}`) };
    }),
    ...github.map((reference, index) => ({
      ...reference,
      status:
        pulls[index]?.data === undefined
          ? undefined
          : pulls[index]?.data?.merged
            ? "done"
            : pulls[index]?.data?.state === "closed"
              ? "cancelled"
              : "in_progress",
      value: reference.key,
    })),
  ].sort((one, two) => one.start - two.start);
  for (const replacement of replacements) {
    if (replacement.start < at) continue;
    whole += raw.slice(at, replacement.start);
    if (replacement.status !== undefined) {
      marks.push(replacement.status);
      whole += `${MARK}${JOIN}`;
    }
    whole += replacement.value;
    at = replacement.end;
  }
  whole += raw.slice(at);
  const widthOf = (words: string) => {
    if (box === undefined) return 0;
    const withoutMarks = words.replaceAll(MARK, "");
    return (
      box.widthOf(withoutMarks, 0.875, unread ? 500 : undefined) +
      (words.length - withoutMarks.length) * 0.875 * box.rem
    );
  };
  const drawn = box === undefined ? whole : cutRowLine(whole, box.width - 60, widthOf);
  let mark = 0;
  const painted: ReactNode[] = [];
  let from = 0;
  for (const match of drawn.matchAll(/\ufffc\u00a0[^\s]+(?:\u00a0·\u00a0)?/gu)) {
    const start = match.index ?? 0;
    painted.push(<WrappingWords key={`words-${from}`} text={drawn.slice(from, start)} />);
    painted.push(
      <span className="whitespace-nowrap" key={start}>
        <StatusGlyph status={marks[mark] ?? ""} />
        {match[0].slice(1)}
      </span>
    );
    mark += 1;
    from = start + match[0].length;
  }
  painted.push(<WrappingWords key={`words-${from}`} text={drawn.slice(from)} />);
  return (
    <span
      className={`mt-1 ml-7 block text-sm leading-5 ${pageInkText} [overflow-wrap:anywhere]${unread ? " font-medium" : ""}`}
      data-thread-first-line=""
      title={whole.replaceAll(`${MARK}${JOIN}`, "").replaceAll(JOIN, " ")}
      {...authorText}
    >
      {reads}
      {painted}
    </span>
  );
}

/** One link, in three groups, top to bottom (content ROW-1 to ROW-19):
 * 1. Kind mark and word, state, urgency, then the right-aligned age and unread count.
 * 2. The root's first line, in at most two lines, cut in script with its whole text as title.
 * 3. The first author's avatar and name, two avatars, +N, replies and document, on one line.
 * The document gives way before the author's name. The avatars and reply count stay whole.
 * A 1,280 px list puts the age after a 224 px kind block; narrower lists put it at the end.
 * Sorting, read marks and keyboard movement belong to the list, not to an individual row. */
export function ThreadRow({
  artifacts = NO_ARTIFACTS,
  box,
  current = false,
  href,
  issueKey,
  mark,
  reader,
  record,
  text,
}: {
  readonly artifacts?: readonly Artifact[];
  readonly box?: OneLineBox;
  readonly current?: boolean;
  readonly href: string;
  readonly issueKey: string;
  readonly mark: string | undefined;
  readonly reader?: string;
  readonly record: ThreadRecord;
  readonly text: RowText;
}): ReactNode {
  const naming = useAgentText();
  const named = useMemo(
    () => threadRow(record, { author: naming.author, project: issueProject(issueKey), reader }),
    [issueKey, naming, reader, record]
  );
  const wide = box !== undefined && box.width >= 1280;
  const phone = box !== undefined && box.width < 400;
  const document = rowDocument(record, artifacts);
  const others = Math.min(2, Math.max(0, named.actors.length - 1));
  const more = Math.max(0, named.actors.length - 3);
  const replies =
    named.replies === 0
      ? undefined
      : `· ${named.replies} ${named.replies === 1 ? THREADS_WORDS.row_reply : THREADS_WORDS.row_replies}`;
  const widthOf = (words: string) => box?.widthOf(words, 0.75) ?? 0;
  // The meta starts 28 px in. Its fixed parts include the first avatar and every 8 px gap.
  const fixed =
    20 +
    8 +
    others * 28 +
    (more > 0 ? widthOf(`+${more}`) + 8 : 0) +
    (replies === undefined ? 0 : widthOf(replies) + 8) +
    (document === undefined ? 0 : 8);
  const meta = rowMeta(
    named.people[0] ?? "",
    document,
    box === undefined ? 0 : box.width - 60 - fixed,
    widthOf
  );
  useRelativeTimeTick();
  const now = Date.now();
  const kindRoom =
    box === undefined
      ? undefined
      : wide
        ? 224
        : box.width - 116 - widthOf(formatAskAge(text.activity, now));
  const kindText =
    named.agent === undefined || kindRoom === undefined || box === undefined
      ? named
      : {
          ...named,
          agent: cutRowWords(
            named.agent,
            (value) =>
              box.widthOf(`${THREADS_WORDS.kinds.message_to} ${value}`, 0.75, 600) <= kindRoom
          ),
        };
  return (
    <li
      aria-current={current ? "true" : undefined}
      className={`border-b ${pageHairBorder}${current ? ` ${pageMarkBg} ${CURRENT_BAR}` : ""}`}
      data-thread-row={record.id}
    >
      <Link
        aria-current={current ? "page" : undefined}
        className={`flex w-full min-w-0 px-4 py-2 ${pageRowHoverBg} ${focusVisibleRing}`}
        to={href}
      >
        <span className="block min-w-0 flex-1">
          <span className="flex min-w-0 items-center gap-2 text-xs leading-4">
            <span
              aria-hidden="true"
              className={`grid size-5 shrink-0 place-items-center rounded ${pageMarkBg} ${pageMutedText}`}
              data-thread-kind-mark=""
            >
              {named.glyph}
            </span>
            <span className={`flex min-w-0 items-center gap-2${wide ? " w-56 flex-none" : ""}`}>
              <span
                className={`min-w-0 whitespace-nowrap font-semibold ${pageInkText}`}
                data-thread-kind=""
                title={named.kind}
                {...pageChrome}
              >
                <KindWords text={kindText} />
              </span>
              {named.state === undefined ? null : (
                <span
                  className={`shrink-0 whitespace-nowrap ${named.waiting ? dsOrangeText : pageMutedText}`}
                  data-thread-state=""
                  {...pageChrome}
                >
                  {named.state}
                </span>
              )}
              {named.urgency === undefined ? null : (
                <span
                  className={`shrink-0 ${record.kind === "ask" && record.root.urgency === "blocking" ? dsRedText : pageMutedText}`}
                  data-thread-urgency=""
                  title={phone ? named.urgency : undefined}
                  {...pageChrome}
                >
                  {phone ? (
                    <svg
                      aria-hidden="true"
                      className="size-4"
                      fill="none"
                      stroke="currentColor"
                      viewBox="0 0 16 16"
                    >
                      <path d="M3 14V2m0 0h9l-2 3 2 3H3" />
                    </svg>
                  ) : (
                    named.urgency
                  )}
                </span>
              )}
            </span>
            {wide ? null : <span className="min-w-0 flex-1" />}
            <span
              className={`shrink-0 text-right whitespace-nowrap tabular-nums ${pageMutedText}${wide ? " min-w-8" : ""}`}
              data-thread-activity=""
            >
              <time
                dateTime={text.activity}
                title={relativeTimeLabel(new Date(text.activity), now)}
                {...authorText}
              >
                {formatAskAge(text.activity, now)}
              </time>
            </span>
            <span
              className={`inline-flex min-w-8 shrink-0 items-center gap-1 font-semibold tabular-nums ${dsLinkText}${wide ? " justify-start" : " justify-end"}`}
            >
              {mark === undefined ? null : (
                <span
                  className="inline-flex items-center gap-1"
                  data-thread-mark=""
                  {...authorText}
                >
                  <span aria-hidden="true" className="size-1.5 rounded-full bg-current" />
                  {mark}
                </span>
              )}
            </span>
          </span>
          <FirstLine box={box} issueKey={issueKey} record={record} unread={mark !== undefined} />
          <span
            className={`mt-1 ml-7 flex min-w-0 items-center gap-2 whitespace-nowrap text-xs leading-4 ${pageMutedText}`}
            data-thread-meta=""
          >
            {named.actors.slice(0, 3).map((actor, index) => (
              <span
                className={`inline-flex shrink-0 items-center${index === 0 ? " min-w-0 gap-2" : ""}`}
                data-thread-person={index === 0 ? "" : undefined}
                data-thread-avatar={index === 0 ? undefined : ""}
                key={`${actor.kind}:${actor.id}`}
                title={named.people[index]}
              >
                <AskAvatar actor={actor} tone="page" />
                {index === 0 ? (
                  <span className={pageInkText} {...authorText}>
                    {meta.name}
                  </span>
                ) : null}
              </span>
            ))}
            {more === 0 ? null : (
              <span className="shrink-0" data-thread-more="" {...authorText}>
                +{more}
              </span>
            )}
            {replies === undefined ? null : (
              <span className="shrink-0" data-thread-replies="" {...pageChrome}>
                {replies}
              </span>
            )}
            {meta.document === undefined ? null : (
              <span className="min-w-0 shrink-0" data-thread-where="" title={document}>
                <span {...pageChrome}>{THREADS_WORDS.row_in} </span>
                <span {...authorText}>{meta.document}</span>
              </span>
            )}
          </span>
        </span>
      </Link>
    </li>
  );
}

/** The message target is a value, not a word of the page. Records also use this component. */
export function KindWords({ text }: { readonly text: RowText }): ReactNode {
  return text.agent === undefined ? (
    text.kind
  ) : (
    <Fragment>
      {`${THREADS_WORDS.kinds.message_to} `}
      <span {...authorText}>{text.agent}</span>
    </Fragment>
  );
}
