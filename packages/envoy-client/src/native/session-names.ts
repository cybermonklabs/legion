import { legacyAgentSubject, topicForms } from "@legion/contracts";
import { taskSubagentOwner } from "../task-subagent-address";

export function isOwnName(session: string, topic: string): boolean {
  const address = topic.slice(topic.lastIndexOf(".") + 1);
  return (
    (address === session || taskSubagentOwner(address) === session) &&
    topicForms(topic).includes(legacyAgentSubject(address))
  );
}
