import type { SessionMailCopy } from "@legion/contracts/envoy-native";
import type { SessionMailOptions } from "../../src/native/follows";
import type { SessionNews, SessionWord } from "../../src/native/session-news";
import type { SessionUnder } from "../../src/native/session-rights";
import { rightsTo } from "./rights";
import { copy, list, page, type Rig, saves, withOptions } from "./session-bench";
import { stored } from "./session-rights-bench";

export const HOUR = 3_600_000;
export const both: SessionUnder = {
  context_id: "a".repeat(64),
  rights: rightsTo("ACME", "OPS"),
};
export const onlyOps: SessionUnder = { context_id: "d".repeat(64), rights: rightsTo("OPS") };

/** The word that ACME is taken away. Its place in the log is ten times its number. */
export const removal = (seq: number, change: Partial<SessionMailCopy> = {}): SessionMailCopy =>
  copy(seq, {
    kind: "project_removed",
    message_id: `w${seq}`,
    ...change,
  } as Partial<SessionMailCopy>);

export const ofOps = (seq: number): SessionMailCopy => copy(seq, { origin_project: "OPS" });

/** What the host has on its disk, and what it has heard of projects. */
export class Disk {
  record: SessionMailOptions["projectRecord"] = "none";
  readonly lines: SessionWord[] = [];
  listSeq = 1n;
  canSave = true;

  /** The program starts under these rights, and the service stores its list under `listSeq`. */
  start(under: SessionUnder, now: number, listSeq = this.listSeq): Rig {
    const rig = withOptions({
      changes: [],
      isNew: false,
      ...(this.record === undefined ? {} : { projectRecord: this.record }),
      savedList: { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: [] },
      listConfirmedAt: now,
    });
    rig.now = now;
    rig.event({ kind: "up", under }).run().answer("list", stored(listSeq));
    this.listSeq = listSeq;
    this.save(rig);
    return rig;
  }

  save(rig: Rig): void {
    while (rig.state.saving !== undefined) {
      if (!this.canSave) return;
      const { id } = rig.state.saving;
      const act = saves(rig).find((one) => one.kind === "save" && one.id === id);
      if (act?.kind === "save") this.#write(act.news);
      rig.event({ kind: "saved", id }).run();
    }
  }

  #write({ projectRecord = this.record, notices = [] }: SessionNews): void {
    this.record = projectRecord;
    this.lines.push(...notices);
  }

  /** The sign-in that the session asked for stands, and its list is stored. */
  signsIn(rig: Rig, under?: SessionUnder): Rig {
    if (under !== undefined) {
      rig.event({ kind: "rights", under }).event({ kind: "up", under }).run();
      this.stores(rig);
    }
    rig.event({ kind: "signed-in-again" }).run();
    return this.stores(rig);
  }

  stores(rig: Rig): Rig {
    this.listSeq += 1n;
    rig.answer("list", stored(this.listSeq));
    this.save(rig);
    return rig;
  }
}

/** The projects that the host has heard at once to be gone. */
export const gone = (rig: Rig): readonly string[] =>
  rig.acts.flatMap((act) =>
    act.kind === "tell" && act.notice.kind === "project-gone" ? [act.notice.project] : []
  );

export const ready = (rig: Rig, copies: readonly SessionMailCopy[] = []): Rig =>
  rig.answer("mail", page(copies));
