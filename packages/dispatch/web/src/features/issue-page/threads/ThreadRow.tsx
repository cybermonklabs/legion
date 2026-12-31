import type { ReactNode } from "react";
import { Link } from "react-router-dom";
import { useRefusedReads } from "../../../api/page-error";
import { Timestamp } from "../../../components/list/age";
import { pageHairBorder, pageRowHoverBg, pageWaitingChip } from "../../../theme/classes";
import {
  focusVisibleRing,
  pageInkText,
  pageMutedText,
  pageQuietText,
} from "../../../theme/shell-classes";
import { redactedApprovalQuestion } from "../../inbox/readable-approval";
import { textSourceOf } from "../../refs/text-references";
import { useNodeLine } from "../node-line";
import { authorText, pageChrome } from "../page-structure";
import { THREADS_WORDS } from "../page-words";
import type { ThreadRecord } from "./thread-records";
import type { RowText } from "./thread-row";

function FirstLine({
  issueKey,
  record,
}: {
  readonly issueKey: string;
  readonly record: ThreadRecord;
}): ReactNode {
  const ask = record.kind === "ask" ? record.root : undefined;
  const post = record.kind === "ask" ? undefined : record.root;
  const refused = useRefusedReads();
  const redacted = ask === undefined ? undefined : redactedApprovalQuestion(ask, refused);
  const { line, reads } = useNodeLine(
    {
      id: record.id,
      source:
        redacted === undefined
          ? textSourceOf(record.kind, record.root.id, issueKey, record.root.question_document)
          : undefined,
      text: redacted ?? ask?.question ?? post?.body ?? "",
      tree: redacted === undefined ? (ask?.question_tree ?? post?.body_tree) : undefined,
      type: record.kind,
    },
    { surface: "node-row-first-line" }
  );
  return (
    <span
      className={`text-sm ${pageInkText} [overflow-wrap:anywhere]`}
      data-thread-first-line=""
      {...authorText}
    >
      {reads}
      {line ?? ""}
    </span>
  );
}

export function ThreadRow({
  href,
  issueKey,
  mark,
  record,
  text,
}: {
  readonly href: string;
  readonly issueKey: string;
  readonly mark: string | undefined;
  readonly record: ThreadRecord;
  readonly text: RowText;
}): ReactNode {
  return (
    <li className={`border-b ${pageHairBorder}`} data-thread-row={record.id}>
      {}
      <Link
        className={`flex w-full min-w-0 rounded-md px-2 py-2 ${pageRowHoverBg} ${focusVisibleRing}`}
        to={href}
      >
        <span className="flex min-w-0 flex-1 flex-col gap-0.5">
          <span className="flex min-w-0 flex-wrap items-baseline gap-x-2 text-xs">
            <span className={`font-medium ${pageMutedText}`} data-thread-kind="" {...pageChrome}>
              <KindWords text={text} />
            </span>
            {}
            <span className={pageQuietText} data-thread-activity="">
              <Timestamp at={text.activity} />
            </span>
            {mark === undefined ? null : (
              <span
                className={`rounded-full border px-1.5 font-semibold tabular-nums ${pageWaitingChip}`}
                data-thread-mark=""
                {...authorText}
              >
                {mark}
              </span>
            )}
          </span>
          <FirstLine issueKey={issueKey} record={record} />
          <span className="flex min-w-0 flex-wrap gap-x-2 text-xs">
            {text.people.map((name) => (
              <span
                className={`${pageMutedText} [overflow-wrap:anywhere]`}
                data-thread-person=""
                key={name}
                {...authorText}
              >
                {name}
              </span>
            ))}
          </span>
        </span>
      </Link>
    </li>
  );
}

export function KindWords({ text }: { readonly text: RowText }): ReactNode {
  return text.agent === undefined ? (
    text.kind
  ) : (
    <>
      {`${THREADS_WORDS.kinds.message_to} `}
      <span {...authorText}>{text.agent}</span>
    </>
  );
}
