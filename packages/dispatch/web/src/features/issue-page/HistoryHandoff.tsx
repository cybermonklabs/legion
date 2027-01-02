import { Button, PaletteScope } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import {
  memo,
  type ReactNode,
  useCallback,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { LoadingLine } from "../../components/LoadingLine";
import { ScrollingText } from "../../components/ScrollingText";
import { useNamedScrollers } from "../../components/scroll-box-names";
import { useFocusHandOff, useRetryHandOff } from "../../hooks/useFocusHandOff";
import { pageMarkBg } from "../../theme/classes";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { MarkdownBody } from "../refs/MarkdownBody";
import { WHOLE_TEXT } from "../refs/task-comments";
import { DetailsErrorLine } from "./details-error";
import type { HandoffBodyReads } from "./handoff-band";
import { type HandoffBodyLoader, handoffBodyQuery } from "./handoff-body-loader";
import { handoffRows, jsonText } from "./handoff-rows";
import { authorText, pageChrome, pressLine } from "./page-structure";
import { ANSWER_LINES, CONTROL_LABELS, sentenceCase } from "./page-words";

const handoffBox = `mt-1 max-h-64 overflow-auto rounded-md p-2 text-xs ${pageMarkBg} ${pageMutedText}`;

const HANDOFF_DATA_LEVELS = 8;

const handoffJsonBox = `${handoffBox} whitespace-pre-wrap [overflow-wrap:anywhere]`;

const KNOWN_FIELDS: Readonly<Record<string, string>> = CONTROL_LABELS.handoff_fields;

export interface HandoffFold {
  readonly folded: (handoffId: string) => boolean;
  readonly setFolded: (handoffId: string, folded: boolean) => void;
}

const NONE_FOLDED: ReadonlySet<string> = new Set();

interface HeldFold {
  readonly ids: ReadonlySet<string>;
  readonly issue: string;
  readonly opened: ReadonlySet<string>;
}

export function useHandoffFold(
  issueKey: string,
  addressed?: { readonly following: string; readonly id: string }
): HandoffFold {
  const [held, setHeld] = useState<HeldFold>(() => ({
    ids: NONE_FOLDED,
    issue: issueKey,
    opened: NONE_FOLDED,
  }));
  let current =
    held.issue === issueKey ? held : { ids: NONE_FOLDED, issue: issueKey, opened: NONE_FOLDED };
  if (addressed !== undefined && !current.opened.has(addressed.following)) {
    const ids = new Set(current.ids);
    ids.delete(addressed.id);
    current = { ids, issue: issueKey, opened: new Set([...current.opened, addressed.following]) };
  }
  if (current !== held) setHeld(current);
  const ids = current.ids;
  return useMemo(
    () => ({
      folded: (handoffId) => ids.has(handoffId),
      setFolded: (handoffId, folded) =>
        setHeld((now) => {
          const kept = now.issue === issueKey ? now : undefined;
          const next = new Set(kept?.ids ?? NONE_FOLDED);
          if (folded) next.add(handoffId);
          else next.delete(handoffId);
          return { ids: next, issue: issueKey, opened: kept?.opened ?? NONE_FOLDED };
        }),
    }),
    [ids, issueKey]
  );
}

export function HistoryHandoff({
  bodies,
  folded,
  handoffId,
  onFold,
}: {
  bodies: HandoffBodyReads;
  folded: boolean;
  handoffId: string;
  onFold: (folded: boolean) => void;
}): ReactNode {
  const fieldsId = useId();
  const expanded = !folded;
  const { loader, watch } = bodies;
  const place = useRef<HTMLSpanElement>(null);
  useLayoutEffect(() => {
    const element = place.current;
    if (element === null || !expanded) return;
    return watch(handoffId, element);
  }, [expanded, handoffId, watch]);
  return (
    <span className="min-w-0 basis-full" ref={place}>
      <PaletteScope name="page">
        <span className={pressLine}>
          <Button
            aria-controls={expanded ? fieldsId : undefined}
            aria-expanded={expanded}
            onClick={() => onFold(expanded)}
            variant="link"
            {...pageChrome}
          >
            {expanded ? CONTROL_LABELS.hide_fields : CONTROL_LABELS.show_fields}
          </Button>
        </span>
      </PaletteScope>
      {expanded ? <HandoffFields handoffId={handoffId} id={fieldsId} loader={loader} /> : null}
    </span>
  );
}

function HandoffFields({
  handoffId,
  id,
  loader,
}: {
  handoffId: string;
  id: string;
  loader: HandoffBodyLoader | undefined;
}): ReactNode {
  const read = useSyncExternalStore(
    useCallback((listener: () => void) => loader?.subscribe(listener) ?? (() => {}), [loader]),
    () => loader?.state(handoffId)
  );
  const failures = read?.failures ?? 0;
  const held = useQuery({ ...handoffBodyQuery(handoffId), staleTime: Number.POSITIVE_INFINITY });
  const body = held.data;
  useEffect(() => {
    if (body !== undefined || failures > 0) loader?.drawn();
  }, [body, failures, loader]);
  const failure = useRef<HTMLSpanElement>(null);
  const handOffTo = () =>
    failure.current?.querySelector<HTMLElement>("button") ?? document.getElementById(id);
  const retry = useRetryHandOff(handOffTo);
  const loadingLeft = useFocusHandOff(handOffTo);
  const fields = useMemo(() => (body === undefined ? undefined : handoffRows(body.body)), [body]);
  if (body === undefined && failures > 0) {
    return (
      <span className="mt-1 block" id={id} ref={failure}>
        <DetailsErrorLine
          error={loader?.error(handoffId)}
          failure={failures}
          message={ANSWER_LINES.handoff_unreadable}
          onRetry={() => loader?.retry(handoffId)}
          {...retry}
          retrying={read?.reading === true}
        />
      </span>
    );
  }
  if (body === undefined) {
    return (
      <LoadingLine
        className="mt-1 text-xs outline-none"
        id={id}
        ref={loadingLeft}
        tabIndex={-1}
        tone="quiet"
        {...pageChrome}
      >
        {ANSWER_LINES.loading_handoff}
      </LoadingLine>
    );
  }
  const trees = body.field_trees;
  if (fields === undefined) {
    return (
      <div
        className={`mt-1 min-w-0 text-xs outline-none [overflow-wrap:anywhere] ${pageInkText}`}
        data-handoff-raw
        data-node-words=""
        id={id}
        tabIndex={-1}
        {...authorText}
      >
        <MarkdownBody
          taskComments={WHOLE_TEXT}
          markdown={body.body}
          surface="issue-page-history-handoff-body"
          tableKey={`handoff:${handoffId}`}
          tree={trees !== undefined && Object.hasOwn(trees, "") ? trees[""] : undefined}
          wholeText
        />
      </div>
    );
  }
  return (
    <dl
      className={`mt-1 flex min-w-0 flex-col gap-2 text-xs outline-none ${pageInkText}`}
      id={id}
      tabIndex={-1}
      {...authorText}
    >
      {fields.map((row) => {
        const { entry, field, label, path } = row;
        const known = Object.hasOwn(KNOWN_FIELDS, field) ? KNOWN_FIELDS[field] : undefined;
        return (
          <div className="min-w-0" data-handoff-field={field} key={`${field}/${label}`}>
            <dt className={`font-medium [overflow-wrap:anywhere] ${pageMutedText}`}>
              {entry !== undefined ? (
                <span {...pageChrome}>
                  {CONTROL_LABELS.handoff_fields.proof} <span {...authorText}>{entry}</span>
                </span>
              ) : known !== undefined ? (
                <span {...pageChrome}>{known}</span>
              ) : (
                <span {...authorText}>{keyWords(field)}</span>
              )}
            </dt>
            <dd className="min-w-0">
              {row.shape === "prose" ? (
                <div className="min-w-0 [overflow-wrap:anywhere]" data-node-words="">
                  <MarkdownBody
                    taskComments={WHOLE_TEXT}
                    markdown={row.text}
                    surface="issue-page-history-handoff-body"
                    tableKey={`handoff:${handoffId}:${path}`}
                    tree={
                      trees !== undefined && Object.hasOwn(trees, path) ? trees[path] : undefined
                    }
                    wholeText
                  />
                </div>
              ) : row.shape === "json" ? (
                <TopLevelData value={row.value} />
              ) : (
                <span className="whitespace-pre-wrap [overflow-wrap:anywhere]">
                  {}
                  {row.text}
                </span>
              )}
            </dd>
          </div>
        );
      })}
    </dl>
  );
}

const TopLevelData = memo(function TopLevelData({ value }: { value: object }): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  const empty = Object.keys(value).length === 0;
  useNamedScrollers(box, { enabled: !empty, name: CONTROL_LABELS.handoff_data, selfOnly: true });
  if (empty) return <NoValue />;
  return (
    <div className={handoffBox} ref={box}>
      <HandoffData level={1} value={value} />
    </div>
  );
});

export function NoValue(): ReactNode {
  return (
    <span className={pageQuietText} {...pageChrome}>
      {CONTROL_LABELS.none}
    </span>
  );
}

function HandoffData({ level, value }: { level: number; value: unknown }): ReactNode {
  if (value !== null && typeof value === "object" && Object.keys(value).length === 0) {
    return <NoValue />;
  }
  if (value !== null && typeof value === "object" && level > HANDOFF_DATA_LEVELS) {
    return (
      <ScrollingText className={handoffJsonBox} name={CONTROL_LABELS.handoff_data_text}>
        {jsonText(value)}
      </ScrollingText>
    );
  }
  if (Array.isArray(value)) {
    return (
      <ol className="flex min-w-0 list-decimal flex-col gap-1 pl-6" data-handoff-list="">
        {value.map((item, index) => (
          // biome-ignore lint/suspicious/noArrayIndexKey: a list can hold one value twice, so an item's place is its identity
          <li className="min-w-0" key={index}>
            <HandoffData level={level + 1} value={item} />
          </li>
        ))}
      </ol>
    );
  }
  if (value !== null && typeof value === "object") {
    return (
      <dl className="flex min-w-0 flex-col gap-1">
        {Object.entries(value).map(([key, member]) => (
          <div className="min-w-0" data-handoff-key={key} key={key}>
            <dt className={`font-medium [overflow-wrap:anywhere] ${pageMutedText}`}>
              <span {...authorText}>{keyWords(key)}</span>
            </dt>
            <dd className="min-w-0 pl-3">
              <HandoffData level={level + 1} value={member} />
            </dd>
          </div>
        ))}
      </dl>
    );
  }
  return (
    <span className={`whitespace-pre-wrap [overflow-wrap:anywhere] ${pageInkText}`}>
      {typeof value === "string" ? value : JSON.stringify(value)}
    </span>
  );
}

function keyWords(key: string): string {
  const words = key
    .replace(/(\p{Ll}|\p{N})(\p{Lu})/gu, "$1 $2")
    .replace(/(\p{Lu})(\p{Lu}\p{Ll})/gu, "$1 $2")
    .split(/[\s_-]+/u)
    .filter((word) => word !== "")
    .map((word) => (word.length > 1 && word === word.toUpperCase() ? word : word.toLowerCase()));
  return words.length === 0 ? key : sentenceCase(words.join(" "));
}
