import type { SessionNews } from "../client";
import { drawn, hasCome, nowOf } from "./lanes";
import type { Client, PendingSave } from "./state";

const AGAIN_MS = 5_000;

export function newsOf(news: Partial<SessionNews>): SessionNews {
  return { answered: [], refused: [], takenOff: [], takenOn: [], ...news };
}

/** One save after the other, in the order in which the news came. */
export function saveLater(client: Client, save: PendingSave): void {
  client.list.saves.push(save);
}

/** Whether a save that has to be through before the next `list` still waits. */
export function isHeldBySave({ list, flaw }: Client): boolean {
  if (flaw === "holds the sign-in for a later save" && list.awaitsLaterSave) return true;
  return list.saves.some(({ isHolding }) => isHolding);
}

export function saveOn(client: Client, pump: () => void): void {
  const { list, outside } = client;
  const [first] = list.saves;
  if (first === undefined || list.isSaving || !hasCome(client, list.savesNotBefore)) return;
  list.isSaving = true;
  outside.save(first.news, (isSaved) => {
    if (client.isGone) return;
    list.isSaving = false;
    const isWordOfTheEnd = first.news.listAskIsOver === true;
    const isTaken =
      isSaved ||
      client.flaw === "never repeats a failed save" ||
      (isWordOfTheEnd && client.flaw === "takes a word that is not saved for the end");
    if (isTaken) {
      list.saves = list.saves.filter((save) => save !== first);
      list.awaitsLaterSave = false;
      first.whenSaved();
    } else {
      list.savesNotBefore = nowOf(client) + drawn(client, AGAIN_MS);
    }
    pump();
  });
}
