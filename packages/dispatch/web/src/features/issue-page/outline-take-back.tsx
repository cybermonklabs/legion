import { useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useRef } from "react";

import { askThreadQuery, issueAsksQuery, whoAmIQuery } from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { IssueAskRow } from "../../api/types";
import { pageFailedText, pageRowAct } from "../../theme/classes";
import { mayTakeBackAnswer } from "../ask-body/answer-change";
import { ASK_RECORD_WORDS } from "../ask-body/ask-body-words";
import { putBackTakenWords } from "../inbox/answer-drafts";
import { useTakeBackAnswer } from "../inbox/take-back-answer";
import { EVENT_FRESH } from "../refs/reference-queries";
import type { TreeNode } from "./issue-tree";
import { LineAct } from "./LineAct";
import { conversationItem, type OutlineWriter } from "./outline-writer";
import { pageChrome } from "./page-structure";

const DRAWING_FRAMES = 10;

const ROW = "[data-node-row]";

const OPTION = "[data-pick-option]";

function focusFirstOption(row: HTMLElement | null): void {
  if (row === null) return;
  const key = row.getAttribute("data-row-key");
  const place = (left: number) => {
    const drawn =
      row.isConnected || key === null
        ? row
        : document.querySelector<HTMLElement>(`${ROW}[data-row-key="${CSS.escape(key)}"]`);
    const active = document.activeElement;
    const loose = active === null || active === document.body || drawn?.contains(active) === true;
    if (drawn === null || !loose) return;
    const option = drawn.querySelector<HTMLElement>(OPTION);
    if (option !== null) {
      option.focus({ preventScroll: true });
      return;
    }
    if (left > 0) requestAnimationFrame(() => place(left - 1));
  };
  place(DRAWING_FRAMES);
}

/** Take back answer, approval or change request on the reader's own answer to a question. */
export function OutlineTakeBack({
  node,
  tabStops,
  writer,
}: {
  readonly node: TreeNode;
  readonly tabStops: boolean;
  readonly writer: OutlineWriter;
}): ReactNode {
  const item = conversationItem(node);
  const asks = useQuery({ ...issueAsksQuery(writer.issueKey), ...EVENT_FRESH });
  const ask = item?.kind === "ask" ? asks.data?.find((row) => row.id === item.id) : undefined;
  if (ask === undefined) return null;
  return <TakeBackAct ask={ask} key={ask.id} tabStops={tabStops} writer={writer} />;
}

function TakeBackAct({
  ask,
  tabStops,
  writer,
}: {
  readonly ask: IssueAskRow;
  readonly tabStops: boolean;
  readonly writer: OutlineWriter;
}): ReactNode {
  const queryClient = useQueryClient();
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  const thread = useQuery({ ...askThreadQuery(ask.id), enabled: false });
  const row = useRef<HTMLElement | null>(null);
  const { issueKey, takenBack } = writer;
  const { control, failure } = useTakeBackAnswer({
    answer: mayTakeBackAnswer(ask, viewer) ? ask.answer : null,
    answers: thread.data?.answers ?? [],
    ask,
    onTakenBack: ({ answer, ask: from }, focus) => {
      putBackTakenWords(from.id, answer.text);
      takenBack(from.id);
      replaceQueryData<IssueAskRow[]>(queryClient, issueAsksQuery(issueKey).queryKey, (rows) =>
        rows?.map((one) =>
          one.id === from.id && one.answer?.at === answer.at
            ? { ...one, answer: null, state: "open" as const }
            : one
        )
      );
      if (focus) focusFirstOption(row.current);
    },
  });
  if (control === undefined && failure === null) return null;
  return (
    <>
      {control === undefined ? null : (
        <LineAct
          data-row-act="take-back"
          line={pageRowAct}
          onClick={(event) => {
            row.current = event.currentTarget.closest<HTMLElement>(ROW);
            control.press(event);
          }}
          pending={control.pending || control.held}
          tabIndex={tabStops ? undefined : -1}
          {...pageChrome}
        >
          {control.pending ? ASK_RECORD_WORDS.taking_back : control.label}
        </LineAct>
      )}
      {failure === null ? null : (
        <span className={pageFailedText} data-row-act-failure="" role="alert" {...pageChrome}>
          {failure}
        </span>
      )}
    </>
  );
}
