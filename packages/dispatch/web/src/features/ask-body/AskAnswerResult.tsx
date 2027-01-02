import { actorActText } from "@legion/contracts/actor-label";
import { DisclosureButton, Icon, type IconName, PaletteScope, TextButton } from "@legion/design/ui";
import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useContext, useId, useLayoutEffect, useState } from "react";

import { whoAmIQuery } from "../../api/queries";
import type { AskWithTrees } from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { useTurnFirstScreen } from "../../components/turn-first-screen";
import { textPrimaryOnSurface } from "../../theme/classes";
import { pageInkText, pageQuietText, textMutedOnSurface } from "../../theme/shell-classes";
import { approvalAnswer } from "../inbox/ask-approval-answer";
import { askTextSource } from "../refs/text-references";
import { AskApprovalLink } from "./AskApprovalLink";
import { AskOptionList } from "./AskOptionList";
import { AnswerResultDrawn } from "./answer-result-drawn";
import { ASK_RECORD_WORDS } from "./ask-body-words";
import type { AskPalette, AskTextRenderer } from "./ask-text";

const TONES = {
  main: { ink: textPrimaryOnSurface, quiet: textMutedOnSurface },
  page: { ink: pageInkText, quiet: pageQuietText },
} as const;

function ResultRow({ children, icon }: { children: ReactNode; icon?: IconName }): ReactNode {
  return (
    <div className="flex items-start gap-2">
      {icon === undefined ? (
        <span aria-hidden className="w-5 shrink-0" />
      ) : (
        <span aria-hidden className="flex h-5 w-5 shrink-0 items-center justify-center">
          <Icon name={icon} />
        </span>
      )}
      <div className="min-w-0 grow">{children}</div>
    </div>
  );
}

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
      <span className={`inline-flex ${TONES[palette].ink}`}>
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
  const [othersOpen, setOthersOpen] = useState(false);
  const othersId = useId();
  const drawn = useContext(AnswerResultDrawn);
  const { answer } = ask;
  const drawnAt = answer?.at ?? null;
  useLayoutEffect(() => {
    if (drawn === null || drawnAt === null) return;
    drawn(ask.id, drawnAt);
    return () => drawn(ask.id, null);
  }, [ask.id, drawn, drawnAt]);
  if (answer === null) return null;
  const tones = TONES[palette];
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
  const when = (
    <>
      {" · "}
      <Timestamp at={answer.at} />
    </>
  );
  const approval = approvalAnswer(ask);
  if (approval !== undefined) {
    return (
      <div
        className={`mt-3 space-y-1 text-sm ${tones.ink}`}
        data-ask-result={approval}
        {...firstScreen}
      >
        <ResultRow icon={approval === "approved" ? "check" : "reply"}>
          <p>
            <Answerer answer={answer} askId={ask.id} />{" "}
            {approval === "approved"
              ? ASK_RECORD_WORDS.approved
              : ASK_RECORD_WORDS.requested_changes}{" "}
            <AskApprovalLink ask={ask} look="record" />
            <span className={tones.quiet}>{when}</span>
            <TakeBackButton palette={palette} takeBack={takeBack} />
          </p>
        </ResultRow>
        {note === null ? null : <ResultRow>{note}</ResultRow>}
      </div>
    );
  }
  const options = ask.options ?? [];
  const chosen = answer.selected ?? [];
  const picked = options.filter((option) => chosen.includes(option.label));
  const others = options.filter((option) => !chosen.includes(option.label));
  return (
    <div
      className={`mt-3 space-y-1 text-sm ${tones.ink}`}
      data-ask-result="answered"
      {...firstScreen}
    >
      {picked.length === 0 ? null : (
        <AskOptionList
          bare
          options={picked}
          palette={palette}
          renderText={renderText}
          selected={chosen}
          source={source}
          spaced={false}
        />
      )}
      {note === null ? null : <ResultRow>{note}</ResultRow>}
      <ResultRow>
        <p className={`text-xs ${tones.quiet}`}>
          <Answerer answer={answer} askId={ask.id} /> {ASK_RECORD_WORDS.answered}
          {when}
          {onChangeAnswer === undefined ? null : (
            <>
              {" · "}
              <span className={`inline-flex ${tones.ink}`}>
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
      </ResultRow>
      {others.length === 0 ? null : (
        <>
          <ResultRow>
            <div className={`text-xs font-medium ${tones.quiet}`}>
              <DisclosureButton
                aria-controls={othersId}
                dense
                onClick={() => setOthersOpen((open) => !open)}
                open={othersOpen}
              >
                {others.length === 1
                  ? ASK_RECORD_WORDS.other_option
                  : `${others.length} ${ASK_RECORD_WORDS.other_options}`}
              </DisclosureButton>
            </div>
          </ResultRow>
          <div hidden={!othersOpen} id={othersId}>
            <AskOptionList
              bare
              options={others}
              palette={palette}
              renderText={renderText}
              selected={[]}
              source={source}
              spaced={false}
            />
          </div>
        </>
      )}
    </div>
  );
}
