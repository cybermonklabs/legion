import type { AskOptionWithTrees, AskWithTrees } from "@legion/contracts";
import { actorActText } from "@legion/contracts/actor-label";
import { Icon, PaletteScope, TextButton } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext, useLayoutEffect } from "react";
import { whoAmIQuery } from "../../api/queries";
import { Timestamp } from "../../components/list/age";
import { useTurnFirstScreen } from "../../components/turn-first-screen";
import { askAnswerBand } from "../../theme/classes";
import { approvalAnswer } from "../inbox/ask-approval-answer";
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

export interface AnswerTakeBackControl {
  /** Held for the second after another write of the ask settles (AskSubmitGuard.holds): drawn busy
   *  with its own label, and a press does nothing. */
  readonly held: boolean;
  readonly label: string;
  readonly pending: boolean;
  readonly press: React.MouseEventHandler<HTMLButtonElement>;
}

function TakeBackButton({
  palette,
  takeBack,
}: {
  palette: AskPalette;
  takeBack: AnswerTakeBackControl | undefined;
}): ReactNode {
  if (takeBack === undefined) return null;
  return (
    <>
      {" · "}
      <span className="inline-flex [&_button]:underline">
        <PaletteScope name={palette === "page" ? "page" : null}>
          <TextButton
            data-ask-take-back=""
            onClick={takeBack.press}
            pending={takeBack.pending || takeBack.held}
            tone="inherit"
          >
            {takeBack.pending ? ASK_RECORD_WORDS.taking_back : takeBack.label}
          </TextButton>
        </PaletteScope>
      </span>
    </>
  );
}

export function AskAnswerResult({
  ask,
  onChangeAnswer,
  palette,
  renderText,
  takeBack,
}: {
  ask: AskWithTrees;
  onChangeAnswer: (() => void) | undefined;
  palette: AskPalette;
  renderText: AskTextRenderer;
  takeBack?: AnswerTakeBackControl | undefined;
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
  const others = options.filter((option) => !chosen.includes(option.label));
  const only = picked.length === 1 ? picked[0] : undefined;
  const instruction = only?.description === "" ? undefined : only?.description;
  const tone =
    approval === "approved" ? band.approved : approval === undefined ? band.neutral : band.changes;
  const act =
    approval === "approved"
      ? ASK_RECORD_WORDS.approved
      : approval === "changes_requested"
        ? ASK_RECORD_WORDS.requested_changes
        : picked.length > 1
          ? `${ASK_RECORD_WORDS.chose} ${picked.length} ${ASK_RECORD_WORDS.of} ${options.length}`
          : only === undefined
            ? ASK_RECORD_WORDS.answered
            : ASK_RECORD_WORDS.chose;
  const optionText = (markdown: string, tree: AskOptionWithTrees["label_tree"]): ReactNode =>
    renderText({ markdown, source, surface: "ask-option-text", tree, variant: "inline" });
  const links =
    approval === undefined ||
    ask.approval === undefined ||
    ask.approval_artifact === undefined ? null : (
      <AskApprovalLink ask={ask} look="record" />
    );
  const changing = onChangeAnswer !== undefined || takeBack !== undefined;
  const wideEnd =
    links === null ? "@min-[30rem]/ask-result:col-start-2" : "@min-[30rem]/ask-result:col-start-3";
  const whenPlace = changing
    ? ""
    : "whitespace-nowrap @min-[16rem]/ask-result:col-start-2 @min-[16rem]/ask-result:row-start-1";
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
            className={`col-start-1 row-start-1 min-w-0 text-sm font-semibold wrap-break-word ${band.ink} [&_img]:h-10 [&_img]:w-auto [&_img]:align-middle`}
            data-ask-result-headline=""
          >
            <Answerer answer={answer} askId={ask.id} /> {act}
            {approval !== undefined || only === undefined ? null : (
              <> {optionText(only.label, only.label_tree)}</>
            )}
          </p>
          {links === null ? null : (
            <p className="col-span-full min-w-0 text-sm @min-[30rem]/ask-result:col-span-1 @min-[30rem]/ask-result:col-start-2 @min-[30rem]/ask-result:row-start-1">
              {links}
            </p>
          )}
          {only === undefined || instruction === undefined ? null : (
            <p
              className={`col-span-full min-w-0 text-sm wrap-break-word ${band.quiet}`}
              data-ask-option-description=""
            >
              {optionText(instruction, only.description_tree)}
            </p>
          )}
          {picked.length < 2 ? null : (
            <div className="col-span-full min-w-0">
              <AskOptionList
                bare
                label={ASK_RECORD_WORDS.chosen}
                options={picked}
                palette={palette}
                renderText={renderText}
                selected={chosen}
                source={source}
                spaced={false}
              />
            </div>
          )}
          {note === null ? null : (
            <div
              className={`col-span-full min-w-0 text-sm ${band.ink}${instruction !== undefined || picked.length > 1 ? " mt-2" : ""}`}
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
                    <TextButton
                      data-ask-change-answer=""
                      onClick={onChangeAnswer}
                      pending={takeBack?.pending}
                      tone="inherit"
                    >
                      {ASK_RECORD_WORDS.change_answer}
                    </TextButton>
                  </PaletteScope>
                </span>
              </>
            )}
            <TakeBackButton palette={palette} takeBack={takeBack} />
          </p>
        </div>
      </div>
      {others.length === 0 ? null : (
        <div className="mx-px mt-3 flex gap-2 px-3">
          <span aria-hidden className="size-5 shrink-0" />
          <div className="min-w-0 grow">
            <AskOptionList
              bare
              heading={ASK_RECORD_WORDS.not_chosen}
              options={others}
              palette={palette}
              renderText={renderText}
              selected={[]}
              source={source}
              spaced={false}
            />
          </div>
        </div>
      )}
    </div>
  );
}
