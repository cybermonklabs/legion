import { Timeline } from "../role-mail-runs/timeline";
import type { RunRights, SessionRunOutside, StartSessionRunClient, TopicChange } from "./client";
import { BEGIN_MS, drawFrom, ms, type Times, timesOf } from "./clock";
import type { FaultTarget, Play, RightsName, Runs } from "./data";
import { lineOf, type RunEvent } from "./events";
import { noHindrances } from "./fanout";
import { FaultCounter, QuietHeartbeats } from "./faults";
import { type HostRecord, newHost } from "./host";
import { askHost, giveToHost, saveAtHost } from "./hosting";
import type { Judge, MakeJudge, Truth } from "./judging";
import { rightsOf, secondsOf } from "./messages";
import { type Outcome, type PlayOptions, type Program, type Running, startFrom } from "./program";
import type { Service } from "./service";
import { type Message, type Moment, newStores, writeList } from "./stores";
import { sendCall } from "./wire";

export const OWN_BOUND_MS = 10_000;
const SETTLE_TURNS = 4;

/** One run on its virtual clock: the program under test, its host, the service and fan-out. */
export class Player {
  readonly clock: Timeline;
  readonly service: Service;
  readonly host: HostRecord;
  readonly messages = new Map<string, Message>();
  readonly moments = new Map<string, Moment>();
  /** How many stores have come back so far, for the names of their new identities. */
  identities = 0;
  savesFailUntil = 0;
  readonly faults: FaultCounter;
  readonly times: Times;
  readonly runs: Runs;
  readonly play: Play;
  readonly log: string[] = [];
  rights: RunRights;
  /** The run lasts until nothing has happened for a time that is not the library's own doing. */
  lastAt: number;
  readonly #judge: Judge;
  readonly #quiet = new QuietHeartbeats();
  readonly #start: StartSessionRunClient;
  readonly #keepsLog: boolean;
  readonly #random: () => number;
  readonly #rights: Record<RightsName | "limited", RunRights>;
  #program: Program | undefined;
  #programs = 0;
  #connections = 0;
  #ids = 0;
  #cancelUp = (): void => undefined;
  #cancelStart = (): void => undefined;

  constructor(
    runs: Runs,
    play: Play,
    start: StartSessionRunClient,
    makeJudge: MakeJudge,
    options: PlayOptions
  ) {
    const { world } = runs;
    const { script } = play;
    const first = Math.min(0, ...script.steps.map(({ at }) => at)) - 1;
    this.runs = runs;
    this.play = play;
    this.clock = new Timeline(BEGIN_MS + ms(first), SETTLE_TURNS);
    this.lastAt = BEGIN_MS + ms(Math.max(...script.steps.map(({ at }) => at)));
    this.times = timesOf(world);
    this.faults = new FaultCounter(play.fault);
    this.#keepsLog = options.keepsLog ?? false;
    this.#random = drawFrom(play.draw);
    this.#start = start;
    const { full, narrow } = world.rights;
    this.#rights = {
      full: rightsOf(full, false),
      narrow: rightsOf(narrow, false),
      limited: rightsOf(full, true),
    };
    this.rights = this.#rights.full;
    const known = Object.values(this.#rights);
    const projectsOf = (context: string) =>
      known.find((one) => one.context === context)?.authority.projects ?? [];
    this.service = {
      world,
      rules: {
        pageLimit: script.page_limit ?? world.page_limit,
        keptForMs: script.kept_for === undefined ? undefined : ms(script.kept_for),
      },
      contexts: { projectsOf, isLimited: (context) => context === this.#rights.limited.context },
      stores: newStores(this.times.firstNumber, this.times.firstLog),
      hindrances: noHindrances(),
      presence: undefined,
    };
    const now = this.clock.now();
    this.host = newHost(now, script.new ?? false);
    if (!script.new) this.#firstList(now);
    this.#judge = makeJudge(this.#truth());
  }

  rightsNamed(name: RightsName | "limited"): RunRights {
    return this.#rights[name];
  }

  #firstList(now: number): void {
    const list = writeList(this.service.stores, {
      logId: this.service.stores.log.id,
      listId: "list-first",
      topics: [],
      context: this.#rights.full.context,
      takenOff: new Map(),
      isEnded: false,
      writtenAt: now,
    });
    this.host.savedList = { at: { logId: list.logId, listSeq: BigInt(list.seq) }, topics: [] };
  }

  #truth(): Truth {
    const { clock, host, service, times } = this;
    return {
      world: this.runs.world,
      times,
      service,
      host,
      now: () => clock.now(),
      after: (wait, run) => clock.setTimer(wait, run),
      status: () => this.#program?.client.status(),
    };
  }

  tell(event: RunEvent): void {
    if (this.#keepsLog) this.log.push(`${secondsOf(this.clock.now())} ${lineOf(event)}`);
    this.#quiet.take(event);
    this.#judge.on(event);
  }

  settle(): void {
    this.#judge.settle();
  }

  after(wait: number, run: () => void): () => void {
    return this.clock.setTimer(wait, run);
  }

  get program(): Program | undefined {
    return this.#program;
  }

  outcome(): Outcome {
    return {
      findings: this.#judge.findings,
      reached: this.faults.reached,
      quietHeartbeats: this.#quiet.found,
      log: this.log,
    };
  }

  /** Starts a program, unless one runs. */
  startProgram(): void {
    if (this.#program !== undefined) return;
    this.#cancelStart();
    this.#programs += 1;
    const start = startFrom(this.host, this.rights, this.#programs);
    this.tell({ kind: "start", start });
    const program: Running = {
      isGone: false,
      isClosing: false,
      connection: undefined,
      notNows: new Map(),
    };
    const running: Program = Object.assign(program, {
      client: this.#start(this.#outsideOf(program), start),
    });
    this.#program = running;
    this.#up(running);
  }

  #outsideOf(program: Running): SessionRunOutside {
    const { clock } = this;
    return {
      clock: {
        now: () => clock.now(),
        setTimer: (wait, run) => clock.setTimer(Math.ceil(wait), () => !program.isGone && run()),
      },
      random: this.#random,
      call: (call, answer) => sendCall(this, program, call, answer),
      give: (given) => giveToHost(this, program, given),
      save: (news, done) => saveAtHost(this, program, news, done),
      wholeList: (done) => askHost(this, program, done),
      tell: (told) => this.tell({ kind: "tell", told }),
    };
  }

  #up(program: Program): void {
    if (program.isGone) return;
    if (program.connection !== undefined) program.connection.isListening = false;
    this.#connections += 1;
    const connection = {
      number: this.#connections,
      rights: this.rights,
      isBroken: false,
      isListening: true,
    };
    program.connection = connection;
    this.tell({ kind: "up", connection: connection.number, rights: this.rights });
    program.client.up(connection.number);
    this.settle();
  }

  #upLater(program: Program): void {
    this.#cancelUp();
    this.#cancelUp = this.after(ms(this.runs.world.reconnect_after), () => this.#up(program));
  }

  setRights(rights: RunRights): void {
    this.rights = rights;
    const program = this.#program;
    if (program === undefined) return;
    this.tell({ kind: "rights", rights });
    program.client.rights(rights);
    this.settle();
    this.#upLater(program);
  }

  breakConnection(): void {
    const program = this.#program;
    const connection = program?.connection;
    if (program === undefined || connection === undefined || connection.isBroken) return;
    connection.isBroken = true;
    connection.isListening = false;
    this.tell({ kind: "down", connection: connection.number });
    program.client.down(connection.number);
    this.settle();
    this.#upLater(program);
  }

  crash(): void {
    const program = this.#program;
    if (program === undefined) return;
    this.tell({ kind: "gone", isCrash: true });
    this.#forget(program);
    program.client.crash();
    if (program.isClosing) return;
    const wait = ms(this.runs.world.restart_after);
    this.lastAt = Math.max(this.lastAt, this.clock.now() + wait);
    this.#cancelStart = this.after(wait, () => this.startProgram());
  }

  #forget(program: Program): void {
    program.isGone = true;
    this.#program = undefined;
    this.#cancelUp();
  }

  close(kind: "stop" | "end", within: number | undefined): void {
    const program = this.#program;
    if (program === undefined || program.isClosing) return;
    program.isClosing = true;
    const bound = within ?? OWN_BOUND_MS;
    this.tell({ kind, bound: this.clock.now() + bound });
    program.client[kind](within);
    this.settle();
    this.after(bound, () => {
      if (program.isGone) return;
      this.tell({ kind: "gone", isCrash: false });
      this.#forget(program);
      program.client.crash();
    });
  }

  handOn(changes: readonly TopicChange[]): void {
    if (this.#program === undefined) return;
    this.tell({ kind: "changes", changes });
    this.#program.client.change(changes);
    this.settle();
  }

  /** Names the fault that is due at a place just reached. The run lasts at least until then. */
  reach(target: FaultTarget): string | undefined {
    const fault = this.faults.reach(target);
    if (fault !== undefined) this.lastAt = Math.max(this.lastAt, this.clock.now());
    return fault;
  }

  nextId(): number {
    this.#ids += 1;
    return this.#ids;
  }
}
