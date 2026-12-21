import {
  type DispatchToolResult,
  optionalString,
  optionalStringArray,
  type SessionContext,
  stringArg,
} from "./context";
import { withWriteRecipients } from "./results";

export async function goalStartCommand(context: SessionContext): Promise<DispatchToolResult> {
  const { args } = context;
  const issue = stringArg(args, "issue");
  const session = optionalString(args, "session");
  const answer = await context
    .newClient()
    .startGoal(
      issue,
      session === undefined ? undefined : { session_id: session },
      optionalString(args, "idempotency_key")
    );
  return withWriteRecipients(
    { text: JSON.stringify(answer, null, 2), details: { issue, answer } },
    answer,
    { json: true }
  );
}

export async function goalStopCommand(context: SessionContext): Promise<DispatchToolResult> {
  const { args } = context;
  const issue = stringArg(args, "issue");
  const client = context.newClient();
  // A re-read after an interrupted DELETE could select a newer goal.
  const goalId =
    optionalString(args, "goal_id") ?? (await client.getIssueGoal(issue)).goal?.goal_id;
  const answer =
    goalId === undefined
      ? { goal: null }
      : await client.stopGoal(issue, goalId, optionalString(args, "idempotency_key"));
  return withWriteRecipients(
    { text: JSON.stringify(answer, null, 2), details: { issue, answer } },
    answer,
    { json: true }
  );
}

export async function goalMeasuresCommand(context: SessionContext): Promise<DispatchToolResult> {
  const { args } = context;
  const issue = optionalString(args, "issue");
  const project = optionalStringArray(args, "project");
  const answer = await context.newClient().getGoalMeasures({
    from: stringArg(args, "from"),
    to: stringArg(args, "to"),
    ...(issue === undefined ? {} : { issue }),
    ...(project === undefined ? {} : { project }),
  });
  return { text: JSON.stringify(answer, null, 2), details: { answer } };
}
