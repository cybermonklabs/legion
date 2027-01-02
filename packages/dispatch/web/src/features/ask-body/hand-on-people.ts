import type { Ask } from "@legion/contracts";
import { peopleWith } from "../../components/PeoplePicker";
import { askWaitingOnPerson } from "../inbox/list-row";
import { ASK_HAND_ON_WORDS } from "./ask-body-words";

export function handOnPeople(ask: Ask, assignee: string | null) {
  const askedOf = askWaitingOnPerson(ask) ?? "";
  return {
    label: ASK_HAND_ON_WORDS.hand_to,
    mode: "single",
    optionLabel: (login: string) =>
      login === assignee ? `${login} ${ASK_HAND_ON_WORDS.assignee}` : login,
    rows: (logins: readonly string[]) => {
      const others = logins.filter((login) => login !== assignee);
      const rest = askedOf === assignee ? others : peopleWith(askedOf, others);
      return assignee === null ? rest : [assignee, ...rest];
    },
    value: askedOf,
  } as const;
}
