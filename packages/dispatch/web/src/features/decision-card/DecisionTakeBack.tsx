import { Button } from "@legion/design/ui";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import type { ReactNode } from "react";
import { askThreadQuery, heldIssueQuery, whoAmIQuery } from "../../api/queries";
import type { AskRead } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { useNearScreen } from "../../hooks/useQueriesOnScreen";
import { compareTimestamps } from "../../lib/timestamps";
import { mayTakeBackAnswer } from "../ask-body/answer-change";
import { ASK_RECORD_WORDS } from "../ask-body/ask-body-words";
import { issueDecisionsQuery } from "../doc/spec-marks";
import { putBackTakenWords } from "../inbox/answer-drafts";
import { answerTakenBack, useTakeBackAnswer } from "../inbox/take-back-answer";
import { isViewer } from "../refs/actor";
import { EVENT_FRESH } from "../refs/reference-queries";

export interface StandingAnswer {
  readonly askId: string;
  readonly at: string;
  readonly by: string;
  readonly issueKey?: string;
}

export function DecisionTakeBack({ answer }: { readonly answer: StandingAnswer }): ReactNode {
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  const client = useQueryClient();
  const issue = useQuery({ ...heldIssueQuery(client, answer.issueKey), enabled: false }).data;
  const open = issue?.closed_at == null;
  const own = isViewer({ id: answer.by, kind: "user" }, viewer);
  const [near, see] = useNearScreen();
  const thread = useQuery({
    ...askThreadQuery(answer.askId),
    ...EVENT_FRESH,
    enabled: own && open && near,
  });
  if (!own || !open) return null;
  return (
    <div data-decision-take-back="" ref={see}>
      {thread.data === undefined ? null : (
        <TakeBackAct at={answer.at} read={thread.data} viewer={viewer} />
      )}
    </div>
  );
}

function TakeBackAct({
  at,
  read: { ask, answers: recorded },
  viewer,
}: {
  readonly at: string;
  readonly read: AskRead;
  readonly viewer: string | undefined;
}): ReactNode {
  const queryClient = useQueryClient();
  const answers = recorded ?? [];
  const current = ask.answer;
  const { control, failure } = useTakeBackAnswer({
    answer:
      current !== null &&
      mayTakeBackAnswer(ask, viewer) &&
      compareTimestamps(current.at, at) === 0 &&
      !answerTakenBack(current, answers)
        ? current
        : null,
    answers,
    ask,
    onTakenBack: ({ answer, ask: from }) => {
      putBackTakenWords(from.id, answer.text);
      if (from.issue_key !== null) {
        void queryClient.invalidateQueries({
          queryKey: issueDecisionsQuery(from.issue_key, true).queryKey,
        });
      }
    },
  });
  return (
    <>
      {control === undefined ? null : (
        <Button onClick={control.press} pending={control.pending || control.held} variant="ghost">
          {control.pending ? ASK_RECORD_WORDS.taking_back : control.label}
        </Button>
      )}
      {failure === null ? null : <QueryError message={failure} />}
    </>
  );
}
