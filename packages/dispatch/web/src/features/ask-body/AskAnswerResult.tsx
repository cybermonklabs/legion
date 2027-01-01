import { actorActText } from "@legion/contracts/actor-label";
import { Icon, PaletteScope, TextButton } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext, useLayoutEffect } from "react";

import { whoAmIQuery } from "../../api/queries";
import type { AskWithTrees } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { useTurnFirstScreen } from "../../components/turn-first-screen";
import { askAnswerBand } from "../../theme/classes";
import { approvalAnswer } from "../inbox/ask-approval-answer";
import { PlainText } from "../refs/plain-text";
import { WHOLE_TEXT } from "../refs/task-comments";
import { askTextSource } from "../refs/text-references";
import { AskApprovalLink } from "./AskApprovalLink";
import { AskOptionList } from "./AskOptionList";
import { AnswerResultDrawn } from "./answer-result-drawn";
import { ASK_RECORD_WORDS } from "./ask-body-words";
import type { AskPalette, AskTextRenderer } from "./ask-text";

function Answerer({
  answer,
  askId,
}: {
  answer: NonNullable<AskWithTrees["answer"]>;
  askId: string;
}): ReactNode {
  const viewer = useQuery(whoAmIQuery()).data?.login;
  return (
    <span
      data-ask-answer-at={answer.at}
      data-ask-answer-result={askId}
      {...{ elementtiming: "issue-answer-result" }}
      key={`${askId}:${answer.at}`}
    >
      {actorActText(answer.user === viewer ? ASK_RECORD_WORDS.you : answer.user, answer.act)}
    </span>
  );
}

const ROW = ["", "row-start-1", "row-start-2", "row-start-3", "row-start-4"] as const;

export function AskAnswerResult({
  ask,
  onChangeAnswer,
  palette,
  renderText,
}: {
  ask: AskWithTrees;
  onChangeAnswer: (() => void) | undefined;
  palette: AskPalette;
  renderText: AskTextRenderer;
}): ReactNode {
  const firstScreen = useTurnFirstScreen();
  const drawn = useContext(AnswerResultDrawn);
  const { answer } = ask;
  const drawnAt = answer?.at ?? null;
  useLayoutEffect(() => {
    if (drawn === null || drawnAt === null) return;
    drawn(ask.id, drawnAt);
    return () => drawn(ask.id, null);
  }, [ask.id, drawn, drawnAt]);
  if (answer === null) return null;
  const band = askAnswerBand[palette];
  const source = askTextSource(ask);
  const note =
    answer.text === null || answer.text === ""
      ? null
      : renderText({
          markdown: answer.text,
          source,
          surface: "answered-ask",
          tree: answer.text_tree,
        });
  const approval = approvalAnswer(ask);
  const options = ask.options ?? [];
  const chosen = answer.selected ?? [];
  const picked = options.filter((option) => chosen.includes(option.label));
  const tone =
    approval === "approved" ? band.approved : approval === undefined ? band.neutral : band.changes;
  const named = approval === undefined && picked.length === 1 ? picked[0] : undefined;
  const act =
    approval === "approved"
      ? ASK_RECORD_WORDS.approved
      : approval === "changes_requested"
        ? ASK_RECORD_WORDS.requested_changes
        : picked.length > 1
          ? `${ASK_RECORD_WORDS.chose} ${picked.length} ${ASK_RECORD_WORDS.of} ${options.length}`
          : ASK_RECORD_WORDS.answered;
  const links =
    approval === undefined ||
    ask.approval === undefined ||
    ask.approval_artifact === undefined ? null : (
      <AskApprovalLink ask={ask} look="record" />
    );
  const changing = onChangeAnswer !== undefined;
  const linksRow = links === null ? 0 : 2;
  const noteRow = note === null ? 0 : linksRow === 0 ? 2 : 3;
  const lastRow = Math.max(1, linksRow, noteRow) + 1;
  const wideEnd =
    links === null ? "@min-[30rem]/ask-result:col-start-2" : "@min-[30rem]/ask-result:col-start-3";
  const whenPlace = changing
    ? ROW[lastRow]
    : `${ROW[lastRow]} whitespace-nowrap @min-[16rem]/ask-result:col-start-2 @min-[16rem]/ask-result:row-start-1`;
  return (
    <div
      className="@container/ask-result mt-4"
      data-ask-result={approval ?? "answered"}
      {...firstScreen}
    >
      <div className={`flex items-baseline gap-2 rounded-lg border px-3 py-3 ${tone.band}`}>
        <span
          aria-hidden
          className={`flex size-5 shrink-0 items-center justify-center rounded-full ${tone.mark} [&_svg]:size-3 [&_svg]:stroke-2`}
        >
          <Icon name={approval === "changes_requested" ? "reply" : "check"} />
        </span>
        <div
          className={`grid min-w-0 grow items-baseline gap-x-3 gap-y-1 grid-cols-[minmax(0,1fr)] ${changing ? "any-pointer-coarse:gap-y-4" : "@min-[16rem]/ask-result:grid-cols-[minmax(0,1fr)_auto]"} ${links === null ? "@min-[30rem]/ask-result:grid-cols-[minmax(0,1fr)_auto]" : "@min-[30rem]/ask-result:grid-cols-[fit-content(60%)_minmax(0,1fr)_auto]"}`}
        >
          <p
            className={`col-start-1 row-start-1 min-w-0 text-sm font-semibold wrap-break-word ${band.ink}`}
            data-ask-result-headline=""
          >
            <Answerer answer={answer} askId={ask.id} />{" "}
            {named === undefined ? (
              act
            ) : (
              <PlainText
                markdown={named.label}
                source={source}
                surface="ask-option-text"
                taskComments={WHOLE_TEXT}
                tree={named.label_tree}
              >
                {(words) =>
                  words === undefined || words === "" ? (
                    act
                  ) : (
                    <>
                      {ASK_RECORD_WORDS.chose} {words}
                    </>
                  )
                }
              </PlainText>
            )}
          </p>
          {links === null ? null : (
            <p
              className={`col-span-full ${ROW[linksRow]} min-w-0 text-sm @min-[30rem]/ask-result:col-span-1 @min-[30rem]/ask-result:col-start-2 @min-[30rem]/ask-result:row-start-1`}
            >
              {links}
            </p>
          )}
          {note === null ? null : (
            <div
              className={`col-span-full ${ROW[noteRow]} min-w-0 text-sm ${band.ink} @min-[30rem]/ask-result:row-start-2`}
              data-ask-result-note=""
            >
              {note}
            </div>
          )}
          <p
            className={`col-start-1 ${whenPlace} text-xs ${band.quiet} @min-[30rem]/ask-result:row-start-1 ${wideEnd}`}
            data-ask-result-when=""
          >
            <Timestamp at={answer.at} />
            {onChangeAnswer === undefined ? null : (
              <>
                {" · "}
                <span className="inline-flex [&_button]:underline">
                  <PaletteScope name={palette === "page" ? "page" : null}>
                    <TextButton data-ask-change-answer="" onClick={onChangeAnswer} tone="inherit">
                      {ASK_RECORD_WORDS.change_answer}
                    </TextButton>
                  </PaletteScope>
                </span>
              </>
            )}
          </p>
        </div>
      </div>
      {options.length === 0 ? null : (
        <div className="mt-3 px-3">
          <AskOptionList
            bare
            options={options}
            palette={palette}
            renderText={renderText}
            selected={chosen}
            source={source}
            spaced={false}
          />
        </div>
      )}
    </div>
  );
}
