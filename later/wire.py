import sys
d=sys.argv[1]
def sub(f,a,b,n=1):
    p=d+'/'+f; s=open(p).read(); assert s.count(a)==n,(f,a,s.count(a)); open(p,'w').write(s.replace(a,b))
sub('host-records-dispatch-gate.ts','  | "signed-out"\n','  | "signed-out"\n  | "unavailable"\n  | "holds-accepts"\n  | "answers-accepts-late"\n  | "holds-pictures"\n')
sub('host-records-dispatch-gate.ts','''      return ended("signed out");
    }
''','''      return ended("signed out");
    }
    if (state === "unavailable") {
      say(answer, 503, "UNAVAILABLE", "the proof's route to Dispatch is not available");
      return ended("not available");
    }
''')
sub('host-records-dispatch-gate.ts','  readonly tries: AnswerTry[] = [];\n','  readonly tries: AnswerTry[] = [];\n  /** The messages whose turn the host asked for, in order. */\n  readonly accepts: string[] = [];\n  /** The pictures that the host asked for, in order. */\n  readonly pictures: string[] = [];\n  private readonly free = new Set<string>();\n')
sub('host-records-dispatch-gate.ts','    const sent: AnswerTry | undefined =\n','    const asked = ACCEPT.exec(target.pathname)?.[1];\n    if (asked !== undefined && request.method !== "GET") this.accepts.push(asked);\n    while (asked !== undefined && this.state === "holds-accepts") await this.changed.promise;\n    if (request.method === "GET" && target.pathname.includes("/artifacts/")) {\n      this.pictures.push(target.pathname);\n      while (this.state === "holds-pictures" && !this.free.has(target.pathname))\n        await this.changed.promise;\n    }\n    const sent: AnswerTry | undefined =\n')
sub('host-records-dispatch-gate.ts','const BEHIND_THE_PROXY =','const ACCEPT =\n  /^\\/api\\/v\\d+\\/(?:messages|comments)\\/([^/]+)\\/deliveries\\/\\d+\\/(?:accept|state)$/;\nconst BEHIND_THE_PROXY =')
sub('host-records-dispatch-gate.ts','  /** Each time that the host sent the answer to `message`, in order. */\n','''  /** Answers for one picture while the state holds the others. */
  letGo(picture: string): void {
    this.free.add(picture);
    this.changed.resolve();
    this.changed = Promise.withResolvers<void>();
  }
  /** Each time that the host sent the answer to `message`, in order. */
''')
sub('host-records-dispatch-gate.ts','        answer.writeHead(status, response.headers);\n        response.pipe(answer);\n        response.on("end", () => ended(`passed on, ${status}`));\n','''        const passOn = (): void => {
          answer.writeHead(status, response.headers);
          response.pipe(answer);
          response.on("end", () => ended(`passed on, ${status}`));
        };
        if (asked !== undefined && state === "answers-accepts-late")
          void this.changed.promise.then(passOn);
        else passOn();
''')
sub('host-records-pi-schedules.ts','  { case: "stop", name: "stop-not-known-retry"','  {\n    case: "stop",\n    name: "corrected-then-stopped",\n    placement: ["local"],\n    run: piCorrectedThenStopped,\n  },\n  {\n    case: "stop",\n    name: "retried-then-stopped",\n    placement: ["local"],\n    run: piRetriedThenStopped,\n  },\n  {\n    case: "stop",\n    name: "behind-a-picture",\n    placement: ["local"],\n    run: piBehindAPicture,\n  },\n  {\n    case: "stop",\n    name: "stopped-while-asking",\n    placement: ["local"],\n    run: piStoppedWhileAsking,\n  },\n  { case: "stop", name: "stop-not-known-retry"')
sub('host-records-pi-schedules.ts','import { receiptTime, reconnectLosses }','''import { piBehindAPicture } from "./host-records-pi-behind-a-picture";
import { piCorrectedThenStopped } from "./host-records-pi-corrected-stop";
import {
  piCorrectedWords,
  piKilledAtTheTake,
  piLateWhileDispatchIsAway,
  piOtherModeAfterTheUpgrade,
  piRetriedThenStopped,
  piRetryWithItsOwnKey,
  piSideQuestionWhileAway,
  piStoppedWhileAsking,
} from "./host-records-pi-later-copies";
import { receiptTime, reconnectLosses }''')
sub('host-records-pi-schedules.ts','  { case: "handled", name: "nats-restore", placement: ["local"], run: streamRestored },\n','''  {
    case: "handled",
    name: "corrected-words",
    placement: ["local"],
    run: piCorrectedWords,
  },
  {
    case: "handled",
    name: "late-while-dispatch-is-away",
    placement: ["local"],
    run: piLateWhileDispatchIsAway,
  },
  {
    case: "handled",
    name: "retry-with-its-own-key",
    placement: ["local"],
    run: piRetryWithItsOwnKey,
  },
  {
    case: "handled",
    name: "side-question-while-away",
    placement: ["local"],
    run: piSideQuestionWhileAway,
  },
  { case: "handled", name: "nats-restore", placement: ["local"], run: streamRestored },
''')
sub('host-records-pi-schedules.ts','  { case: "upgrade", name: "cut-command"','''  {
    case: "upgrade",
    name: "killed-at-the-take",
    placement: ["local"],
    base: true,
    run: piKilledAtTheTake,
  },
  {
    case: "upgrade",
    name: "other-mode-after-the-upgrade",
    placement: ["local"],
    base: true,
    run: piOtherModeAfterTheUpgrade,
  },
  { case: "upgrade", name: "cut-command"''')
import os
NAMES=[("handled","retry-with-its-own-key"),("handled","corrected-words"),("handled","late-while-dispatch-is-away"),("upgrade","other-mode-after-the-upgrade"),("upgrade","killed-at-the-take")]
def row(host,case,name,base): return '  { %scase: "%s", name: "%s", placement: ["local"]%s },\n'%(host,case,name,', base: true' if base else '')
if os.path.exists(d+'/host-records-codex-later-copies.ts'):
    a='  { host: "codex", case: "upgrade", name: "legacy-takeover", placement: ["local"], base: true },\n'
    sub('host-records-codex-schedules.ts',a,''.join(row('host: "codex", ',c,n,c=='upgrade') for c,n in NAMES+[('upgrade','killed-after-the-hook')])+a)
    sub('host-records-codex-scenarios.ts','import { CodexModel } from "./host-records-codex-model";\n','import {\n  codexCorrectedWords,\n  codexKilledAfterTheHook,\n  codexKilledAtTheTake,\n  codexLateWhileDispatchIsAway,\n  codexOtherModeAfterTheUpgrade,\n  codexRetryWithItsOwnKey,\n} from "./host-records-codex-later-copies";\nimport { CodexModel } from "./host-records-codex-model";\n')
    sub('host-records-codex-scenarios.ts','        case "upgrade/legacy-takeover":\n','        case "upgrade/killed-after-the-hook":\n          await codexKilledAfterTheHook(this, dir);\n          break;\n        case "upgrade/killed-at-the-take":\n          await codexKilledAtTheTake(this, dir);\n          break;\n        case "upgrade/other-mode-after-the-upgrade":\n          await codexOtherModeAfterTheUpgrade(this, dir);\n          break;\n        case "handled/retry-with-its-own-key":\n          await codexRetryWithItsOwnKey(this, dir);\n          break;\n        case "handled/corrected-words":\n          await codexCorrectedWords(this, dir);\n          break;\n        case "handled/late-while-dispatch-is-away":\n          await codexLateWhileDispatchIsAway(this, dir);\n          break;\n        case "upgrade/legacy-takeover":\n')
if os.path.exists(d+'/host-records-claude-later-copies.ts'):
    a='  { case: "upgrade", name: "legacy-takeover", placement: ["local"], base: true },\n'
    sub('host-records-options.ts',a,''.join(row('',c,n+b,c=='upgrade') for c,n in NAMES+[('upgrade','killed-after-the-note')] for b in ('','-by-bridge'))+a)
    sub('host-records-scenarios.ts','import { type RetrySession, retriedInTheOtherMode }','import {\n  claudeCorrectedWords,\n  claudeKilledAfterTheNote,\n  claudeKilledAtTheTake,\n  claudeLateWhileDispatchIsAway,\n  claudeOtherModeAfterTheUpgrade,\n  claudeRetryWithItsOwnKey,\n} from "./host-records-claude-later-copies";\nimport { type RetrySession, retriedInTheOtherMode }')
    sub('host-records-scenarios.ts','    if (schedule.name === "cut-off-turn") {\n','''    const later = {
      "corrected-words": claudeCorrectedWords,
      "killed-after-the-note": claudeKilledAfterTheNote,
      "killed-at-the-take": claudeKilledAtTheTake,
      "retry-with-its-own-key": claudeRetryWithItsOwnKey,
      "late-while-dispatch-is-away": claudeLateWhileDispatchIsAway,
      "other-mode-after-the-upgrade": claudeOtherModeAfterTheUpgrade,
    }[schedule.name.replace(BY_BRIDGE, "")];
    if (later !== undefined) {
      await this.inOwnSessions(() => later(this, dir, !schedule.name.endsWith(BY_BRIDGE)));
      return;
    }
    if (schedule.name === "cut-off-turn") {
''')
if os.path.exists(d+'/host-records-new-workspace.ts'):
    a='  { case: "startup", name: "keeper-message", placement: ["local"] },\n'
    sub('host-records-options.ts',a,a+'  { case: "startup", name: "new-workspace", placement: ["local"] },\n')
    sub('host-records-scenarios.ts','    if (schedule.name === "cut-off-turn") {\n','    if (schedule.name === "new-workspace") {\n      await this.inOwnSessions(() => newWorkspace(this, dir));\n      return;\n    }\n    if (schedule.name === "cut-off-turn") {\n')
    sub('host-records-scenarios.ts','import { originCollision,' if 'import { originCollision,' in open(d+'/host-records-scenarios.ts').read() else 'import type { Relay } from "./host-records-relay-wire";\n','import { newWorkspace } from "./host-records-new-workspace";\nimport type { Relay } from "./host-records-relay-wire";\n')
    sub('host-records-host.ts','  localKeeper = false;\n','  localKeeper = false;\n  /** What a local launcher\'s start adds to the environment that the launcher itself reads. */\n  launcherEnvironment: Readonly<Record<string, string>> = {};\n  /** How many starts of a program that does not exist go before the next start, in a local launcher. */\n  startsThatFail = 0;\n  /** The launcher\'s answers to those starts. */\n  readonly refusals: string[] = [];\n')
    s=open(d+'/host-records-host.ts').read()
    i=s.index('  private async startLocalLauncher('); j=s.index('  async startPod(',i); f=s[i:j]
    old='''    const env = cleanEnvironment({'''
    assert f.count(old)==1; f=f.replace(old,'''    const environment = cleanEnvironment({
      HOST_RECORDS_RUN: this.run,
      HOME: home,
      LEGION_CLAUDE_SESSION_ID: this.id,
      CLAUDE_CONFIG_DIR: join(this.root, "config"),
      OMP_SESSION_STORAGE: "sql",
      OMP_SESSION_SQL_DSN_FILE: this.rig.databaseFile,
      OMP_SESSION_SQL_CREATE_TABLE: "1",
      ...this.launcherEnvironment,
    });
    for (; this.startsThatFail > 0; this.startsThatFail -= 1) {
      const answer = await this.rpc!.call({
        type: "launcher_start",
        id: randomUUID(),
        generation: this.generation,
        claim: this.run,
        argv: ["/host-records-no-such-program"],
        env: Object.entries(environment).flatMap(([name, value]) =>
          value === undefined ? [] : [`${name}=${value}`]
        ),
        ...(resume ? { resumeFile: await this.sqlTranscriptPath() } : {}),
      });
      assert.equal(answer.ok, false, "The launcher started a program that does not exist");
      this.refusals.push(String(answer.error));
      this.generation += 1;
      mkdirSync(join(this.dir, `launch-${this.generation}`), { recursive: true });
    }
    const env = cleanEnvironment({
      ...this.launcherEnvironment,''')
    open(d+'/host-records-host.ts','w').write(s[:i]+f+s[j:])
if os.path.exists(d+'/host-records-command-delay.ts'):
    sub('host-records-pi-schedules.ts','import { receiptTime, reconnectLosses }','import { piDelayedCommand } from "./host-records-command-delay-pi";\nimport { receiptTime, reconnectLosses }')
    a='  { case: "handled", name: "nats-restore", placement: ["local"], run: streamRestored },\n'
    sub('host-records-pi-schedules.ts',a,''.join('  { case: "handled", name: "command-delay-%s", placement: ["local"], run: (scenarios, dir) => piDelayedCommand(scenarios, dir, "%s") },\n'%(kind,kind) for kind in ('restart','store'))+a)
    a='  { case: "upgrade", name: "legacy-takeover", placement: ["local"], base: true },\n'
    sub('host-records-options.ts',a,''.join(row('','handled','command-delay-'+kind+bridge,False) for kind in ('restart','store','turn') for bridge in ('','-by-bridge'))+a)
    sub('host-records-scenarios.ts','import { type RetrySession, retriedInTheOtherMode }','import { claudeDelayedCommand } from "./host-records-command-delay-claude";\nimport type { CommandDelay } from "./host-records-command-delay";\nimport { type RetrySession, retriedInTheOtherMode }')
    a='    const later = {\n'
    sub('host-records-scenarios.ts',a,'''    const delayed = /^command-delay-(restart|store|turn)$/.exec(schedule.name.replace(BY_BRIDGE, ""));
    if (delayed !== null) {
      await this.inOwnSessions(() => claudeDelayedCommand(this, dir, !schedule.name.endsWith(BY_BRIDGE), delayed[1] as CommandDelay));
      return;
    }
'''+a)
if os.path.exists(d+'/host-records-pi-two-sessions.ts'):
    sub('host-records-pi-schedules.ts','import { receiptTime, reconnectLosses }','import { piTwoSessions } from "./host-records-pi-two-sessions";\nimport { receiptTime, reconnectLosses }')
    a='  { case: "handled", name: "nats-restore", placement: ["local"], run: streamRestored },\n'
    sub('host-records-pi-schedules.ts',a,'  { case: "follows", name: "two-sessions", placement: ["local", "pod"], run: piTwoSessions },\n'+a)
if os.path.exists(d+'/host-records-envoy-only-stop.ts'):
    a='  { case: "stop", name: "stop-not-known-retry"'
    a='  { case: "stop", name: "stop-not-known-retry"'
    sub('host-records-options.ts',a,'  { case: "stop", name: "still-in-envoy", placement: ["local"] },\n  { case: "stop", name: "still-in-envoy-by-bridge", placement: ["local", "pod"] },\n'+a)
    sub('host-records-scenarios.ts','import { type RetrySession, retriedInTheOtherMode }','import { claudeEnvoyOnlyStop } from "./host-records-envoy-only-stop";\nimport { type RetrySession, retriedInTheOtherMode }')
    a='    const later = {\n'
    sub('host-records-scenarios.ts',a,'''    if (schedule.case === "stop" &&
        ["still-in-envoy", "still-in-envoy-by-bridge"].includes(schedule.name)) {
      await this.inOwnSessions(() =>
        claudeEnvoyOnlyStop(this, dir, !schedule.name.endsWith(BY_BRIDGE))
      );
      return;
    }
'''+a)
sub('host-records-pi-host.ts','    this.storage = placement === "pod" ? "sql" : (start.storage ?? "file");','    this.storage = placement === "pod" ? "sql" : (start.storage ?? (process.env.HOST_RECORDS_PI_STORAGE === "sql" ? "sql" : "file"));')
sub('host-records-pi-host.ts','    this.environment = start.environment ?? {};','    record(join(dir, "actual-storage.jsonl"), { storage: this.storage, placement });\n    this.environment = start.environment ?? {};')
sub('host-records-pi-host.ts','  Refusal,\n  until,','  Refusal,\n  record,\n  until,')
if os.path.exists(d+'/host-records-pi-old-host-fence.ts'):
    sub('host-records-pi-schedules.ts','import { receiptTime, reconnectLosses }','import { piOldHostFence } from "./host-records-pi-old-host-fence";\nimport { receiptTime, reconnectLosses }')
    a='  { case: "outage", name: "killed-in-the-save"'
    sub('host-records-pi-schedules.ts',a,'  { case: "outage", name: "old-host-fence", placement: ["local"], run: piOldHostFence },\n'+a)
sub('host-records-host.ts','      claim: this.run,\n','      claim: this.run,\n      taskScope: true,\n',2 if os.path.exists(d+'/host-records-new-workspace.ts') else 1)
if os.path.exists(d+'/host-records-pi-sql-row-watch.ts'):
    sub('host-records-pi-handled.ts','import { killedAtTheRow, watchForRow }','import { watchForPiRow } from "./host-records-pi-sql-row-watch";\nimport { killedAtTheRow }')
    sub('host-records-pi-handled.ts','''      const file = host.journalFile();
      assert(file !== undefined, "The session has no journal file");
      const { pid } = await host.state();
      const stopped = await watchForRow({
        file,
''','''      const { pid } = await host.state();
      const stopped = await watchForPiRow({
        host,
''')
    sub('host-records-retry-in-the-other-mode.ts','import { watchForRow } from "./host-records-kill-at-the-row";','import { watchForPiRow } from "./host-records-pi-sql-row-watch";')
    sub('host-records-retry-in-the-other-mode.ts','''  const file = host.journalFile();
  assert(file !== undefined, "The session has no journal file");
  const { pid } = await host.state();
  const stopped = await watchForRow({
    file,
''','''  const { pid } = await host.state();
  const stopped = await watchForPiRow({
    host,
''')
    sub('host-records-pi-later-copies.ts','import { watchForRow } from "./host-records-kill-at-the-row";','import { watchForPiRow } from "./host-records-pi-sql-row-watch";')
    sub('host-records-pi-later-copies.ts','''      const file = host.journalFile();
      assert(file !== undefined, "The session has no journal file");
      const { pid } = await host.state();
      const stopped = await watchForRow({
        file,
''','''      const { pid } = await host.state();
      const stopped = await watchForPiRow({
        host,
''')
if os.path.exists(d+'/host-records-pi-stopped-journal.ts'):
    sub('host-records-pi-handled.ts','import assert from "node:assert/strict";','import assert from "node:assert/strict";\nimport { appendStopped } from "./host-records-pi-stopped-journal";')
    sub('host-records-pi-handled.ts','    host.appendStopped(\n','    await appendStopped(host,\n')
    sub('host-records-pi-upgrade.ts','import assert from "node:assert/strict";','import assert from "node:assert/strict";\nimport { appendStopped, truncateStopped } from "./host-records-pi-stopped-journal";')
    sub('host-records-pi-upgrade.ts','    host.truncateStopped(\n','    await truncateStopped(host,\n')
    sub('host-records-pi-upgrade.ts','    host.appendStopped([\n','    await appendStopped(host, [\n')
if os.path.exists(d+'/host-records-early-return.ts'):
    sub('host-records-pi-schedules.ts','import { receiptTime, reconnectLosses }','import { piEarlyReturn, piEarlyReturnResumeOnly } from "./host-records-early-return";\nimport { receiptTime, reconnectLosses }')
    a='  { case: "upgrade", name: "cut-command"'
    sub('host-records-pi-schedules.ts',a,'  { case: "upgrade", name: "early-return", placement: ["local"], base: true, run: piEarlyReturn },\n  { case: "upgrade", name: "early-return-synthetic-resume-only", placement: ["local"], base: true, run: piEarlyReturnResumeOnly },\n'+a)
    a='  { host: "codex", case: "upgrade", name: "legacy-takeover", placement: ["local"], base: true },\n'
    sub('host-records-codex-schedules.ts',a,row('host: "codex", ','upgrade','early-return',True)+row('host: "codex", ','upgrade','early-return-synthetic-resume-only',True)+row('host: "codex", ','upgrade','early-return-missing-records',True)+a)
    sub('host-records-codex-scenarios.ts','import { CodexModel } from "./host-records-codex-model";','import { codexEarlyReturn, codexEarlyReturnResumeOnly, codexEarlyReturnMissingRecords } from "./host-records-early-return";\nimport { CodexModel } from "./host-records-codex-model";')
    sub('host-records-codex-scenarios.ts','        case "upgrade/legacy-takeover":','        case "upgrade/early-return":\n          await codexEarlyReturn(this, dir);\n          break;\n        case "upgrade/early-return-synthetic-resume-only":\n          await codexEarlyReturnResumeOnly(this, dir);\n          break;\n        case "upgrade/early-return-missing-records":\n          await codexEarlyReturnMissingRecords(this, dir);\n          break;\n        case "upgrade/legacy-takeover":')
    a='  { case: "upgrade", name: "legacy-takeover", placement: ["local"], base: true },\n'
    sub('host-records-options.ts',a,row('','upgrade','early-return',True)+row('','upgrade','early-return-synthetic-resume-only',True)+row('','upgrade','early-return-missing-records',True)+a)
    sub('host-records-scenarios.ts','import type { Relay } from "./host-records-relay-wire";','import { claudeEarlyReturn, claudeEarlyReturnResumeOnly, claudeEarlyReturnMissingRecords } from "./host-records-early-return";\nimport type { Relay } from "./host-records-relay-wire";')
    a='    const later = {\n'
    sub('host-records-scenarios.ts',a,'    if (schedule.name === "early-return") {\n      await this.inOwnSessions(() => claudeEarlyReturn(this, dir));\n      return;\n    }\n    if (schedule.name === "early-return-synthetic-resume-only") {\n      await this.inOwnSessions(() => claudeEarlyReturnResumeOnly(this, dir));\n      return;\n    }\n    if (schedule.name === "early-return-missing-records") {\n      await this.inOwnSessions(() => claudeEarlyReturnMissingRecords(this, dir));\n      return;\n    }\n'+a)
if os.path.exists(d+'/host-records-codex-dropped-hook.ts'):
    a='  { host: "codex", case: "handled", name: "after-answer"'
    sub('host-records-codex-schedules.ts',a,row('host: "codex", ','handled','dropped-hook',False)+a)
    sub('host-records-codex-scenarios.ts','import { CodexModel } from "./host-records-codex-model";','import { codexDroppedHook } from "./host-records-codex-dropped-hook";\nimport { CodexModel } from "./host-records-codex-model";')
    sub('host-records-codex-scenarios.ts','        case "handled/after-answer":','        case "handled/dropped-hook":\n          await codexDroppedHook(this, dir);\n          break;\n        case "handled/after-answer":')
if os.path.exists(d+'/host-records-codex-follow-restore.ts'):
    a='  { host: "codex", case: "handled", name: "after-answer"'
    sub('host-records-codex-schedules.ts',a,row('host: "codex", ','handled','nats-restore-person-and-topic',False)+a)
    a='  { host: "codex", case: "upgrade", name: "legacy-takeover"'
    sub('host-records-codex-schedules.ts',a,row('host: "codex", ','upgrade','replay-inode-follows',True)+a)
    sub('host-records-codex-scenarios.ts','import { CodexModel } from "./host-records-codex-model";','import { codexReplayInodeFollows, codexNatsPersonAndTopic } from "./host-records-codex-follow-restore";\nimport { CodexModel } from "./host-records-codex-model";')
    sub('host-records-codex-scenarios.ts','        case "handled/after-answer":','        case "handled/nats-restore-person-and-topic":\n          await codexNatsPersonAndTopic(this, dir);\n          break;\n        case "handled/after-answer":')
    sub('host-records-codex-scenarios.ts','        case "upgrade/legacy-takeover":','        case "upgrade/replay-inode-follows":\n          await codexReplayInodeFollows(this, dir);\n          break;\n        case "upgrade/legacy-takeover":')
if os.path.exists(d+'/host-records-codex-layout.ts'):
    sub('host-records-codex-host.ts','import assert from "node:assert/strict";','import assert from "node:assert/strict";\nimport { codexLayout, prepareCodexLayout } from "./host-records-codex-layout";')
    sub('host-records-codex-host.ts','  readonly rig: Rig;\n','  readonly rig: Rig;\n  readonly layout = codexLayout();\n')
    sub('host-records-codex-host.ts','    this.root = parent?.root ?? mkdtempSync(join(cacheDirectory(), "hrc-"));','    this.root = parent?.root ?? this.layout?.root ?? mkdtempSync(join(cacheDirectory(), "hrc-"));\n    if (this.layout) prepareCodexLayout(this.layout, model.url, install.head.work);')
    sub('host-records-codex-host.ts','new QueueWatch(this.root, join(dir, "queue-runs.jsonl"))','new QueueWatch(this.root, join(dir, "queue-runs.jsonl"), this.codexHome)')
    sub('host-records-codex-host.ts','    else this.prepareHome();','    else if (!this.layout?.restore) this.prepareHome();\n    else {\n      mkdirSync(join(this.home, ".config", "legion"), { recursive: true });\n      this.writeEnvoyConfig(this.rig.dispatch);\n      writeFileSync(this.machineTokenFile, "host-records-proof-placeholder", { mode: 0o600 });\n    }')
    for getter,child in [('codexHome','c'),('home','h'),('cwd','w'),('tmp','t'),('proofDir','p')]:
        sub('host-records-codex-host.ts',f'    return join(this.root, "{child}");',f'    return this.layout?.{getter} ?? join(this.root, "{child}");')
    sub('host-records-codex-host.ts','      XDG_STATE_HOME: join(this.home, ".local", "state"),','      XDG_STATE_HOME: this.layout ? process.env.XDG_STATE_HOME : join(this.home, ".local", "state"),\n      ...(this.layout ? {\n        XDG_CACHE_HOME: process.env.XDG_CACHE_HOME,\n        XDG_DATA_HOME: process.env.XDG_DATA_HOME,\n        XDG_RUNTIME_DIR: process.env.XDG_RUNTIME_DIR,\n      } : {}),')
    sub('host-records-codex-process.ts','    readonly evidence: string\n','    readonly evidence: string,\n    readonly codexHome = `${root}/c`\n')
    sub('host-records-codex-process.ts','environment.includes(`CODEX_HOME=${this.root}/c`)','environment.includes(`CODEX_HOME=${this.codexHome}`)')
    sub('host-records-codex-host.ts','this.mode === "shared" && this.podSession !== undefined','this.mode === "shared" && (this.podSession !== undefined || this.layout !== undefined)')
if os.path.exists(d+'/host-records-codex-review-orders.ts'):
    a='  { host: "codex", case: "handled", name: "after-answer"'
    sub('host-records-codex-schedules.ts',a,row('host: "codex", ','handled','queued-before-next',False)+a)
    a='  { host: "codex", case: "upgrade", name: "legacy-takeover"'
    sub('host-records-codex-schedules.ts',a,row('host: "codex", ','upgrade','attempt-two-after-72h',True)+a)
    sub('host-records-codex-scenarios.ts','import { CodexModel } from "./host-records-codex-model";','import { codexQueuedOrder, codexRetryAfter72h } from "./host-records-codex-review-orders";\nimport { CodexModel } from "./host-records-codex-model";')
    sub('host-records-codex-scenarios.ts','        case "handled/after-answer":','        case "handled/queued-before-next":\n          await codexQueuedOrder(this, dir);\n          break;\n        case "handled/after-answer":')
    sub('host-records-codex-scenarios.ts','        case "upgrade/legacy-takeover":','        case "upgrade/attempt-two-after-72h":\n          await codexRetryAfter72h(this, dir);\n          break;\n        case "upgrade/legacy-takeover":')
