import { legacyAgentSubject, perSessionForm, topicForms } from "@legion/contracts";
import {
  DISPATCH_AGENT_PREFIX,
  ENVOY_NOTICE_PREFIX,
  GITHUB_MERGE_STATE_PREFIX,
} from "@legion/contracts/envoy-native";
import { taskSubagentOwner } from "../task-subagent-address";

/** @internal A topic that brings only the session's direct mail. The service leaves it out of each list without a word, but it
 * refuses a limited member its own merge states. */
export function isOwnName(session: string, topic: string): boolean {
  if (topic.startsWith(`${GITHUB_MERGE_STATE_PREFIX}${session}.`)) return true;
  const lanes = [`${DISPATCH_AGENT_PREFIX}*.${session}`, `${ENVOY_NOTICE_PREFIX}*.${session}`];
  if (perSessionForm(topic)?.session === session || lanes.includes(topic)) return true;
  const address = topic.slice(topic.lastIndexOf(".") + 1);
  return (
    (address === session || taskSubagentOwner(address) === session) &&
    topicForms(topic).includes(legacyAgentSubject(address))
  );
}
