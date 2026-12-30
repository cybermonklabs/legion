import type { RunGiven, SessionNews, TopicChange } from "./client";
import { ms } from "./clock";
import type { Give, Save } from "./events";
import { hostWordFor, itemKey, keepWord, wholeListOf, writeNews } from "./host";
import type { Player } from "./player";
import type { Running } from "./program";

/** Hands an item to the host. It is false if the giving itself fails. */
export function giveToHost(player: Player, program: Running, given: RunGiven): boolean {
  if (program.isGone) return false;
  const { item, notNows } = given;
  const { world } = player.runs;
  const now = player.clock.now();
  const key = itemKey(item);
  const connection = program.connection?.number ?? 0;
  const give: Give = { id: player.nextId(), item, key, notNows, at: now, connection };
  player.tell({ kind: "give", give });
  const fault = player.reach("give");
  const heard = program.notNows.get(key) ?? 0;
  const putOff = (): void => {
    program.notNows.set(key, heard + 1);
  };
  if (fault === "host_not_given") {
    putOff();
    player.tell({ kind: "word", give, word: "not-now" });
    return false;
  }
  const message = player.messages.get(key);
  const said = hostWordFor(player.host, item, message, world.host_takes, now);
  const word = fault === "host_not_now" || notNows < heard ? "not-now" : said.word;
  const takes = fault === "host_waits" ? ms(world.save_waits) : notNows < heard ? 0 : said.takes;
  player.lastAt = Math.max(player.lastAt, now + takes);
  player.after(takes, () => {
    if (program.isGone) return;
    if (fault === "crash_before_save") return player.crash();
    keepWord(player.host, item, word);
    if (fault === "crash_after_save") return player.crash();
    if (word === "not-now") putOff();
    player.tell({ kind: "word", give, word });
    given.answer(word);
    player.settle();
  });
  if (fault === "host_stops") player.close("stop", undefined);
  if (fault === "host_ends") player.close("end", undefined);
  return true;
}

/** The host writes news of the list, one at a time. */
export function saveAtHost(
  player: Player,
  program: Running,
  news: SessionNews,
  done: (isSaved: boolean) => void
): void {
  if (program.isGone) return;
  const { world } = player.runs;
  const now = player.clock.now();
  const save: Save = { id: player.nextId(), news, at: now };
  player.tell({ kind: "save", save });
  const fault = player.reach("save");
  if (fault === "save_fails_long") player.savesFailUntil = now + ms(world.save_waits);
  const isSaved = fault !== "save_fails" && now >= player.savesFailUntil;
  player.after(ms(fault === "save_waits" ? world.save_waits : world.save_after), () => {
    if (program.isGone) return;
    if (fault === "crash_before_save") return player.crash();
    if (isSaved) writeNews(player.host, news);
    if (fault === "crash_after_save") return player.crash();
    player.tell({ kind: "saved", save, isSaved });
    done(isSaved);
    player.settle();
  });
}

/** The host names its topics, if it knows them. */
export function askHost(
  player: Player,
  program: Running,
  done: (topics: readonly TopicChange[] | "not-known") => void
): void {
  if (program.isGone) return;
  const { world } = player.runs;
  player.tell({ kind: "ask" });
  const fault = player.reach("whole");
  player.after(ms(fault === "save_waits" ? world.save_waits : world.save_after), () => {
    if (program.isGone) return;
    if (fault === "crash_before_save") return player.crash();
    const topics = wholeListOf(player.host);
    if (fault === "crash_after_save") return player.crash();
    player.tell({ kind: "topics", topics });
    done(topics);
    player.settle();
  });
}
