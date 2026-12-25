function sqlString(value: string) {
  return `'${value.replaceAll("\\", "\\\\").replaceAll("'", "\\'")}'`;
}

const escaped = String.raw`\\[\s\S]`;
const continuation = String.raw`\\\r?\n`;
const singleQuote = "'[^']*'";
const backticks = String.raw`\x60(?:[^\x60\\]|\\[\s\S])*\x60`;
const variable = String.raw`\$(?:[A-Za-z_][A-Za-z0-9_]*|[0-9!?#*@-]|\$)`;
const quoted = (parts: string[]) => `"(?:[^"\\\\$\\x60]|${parts.join("|")})*\\$?"`;
let expansions = [escaped, backticks, variable];
for (let depth = 0; depth < 2; depth++) {
  const contents = [singleQuote, quoted(expansions), ...expansions].join("|");
  expansions = [
    escaped,
    backticks,
    variable,
    String.raw`\$\((?:[^()'"\\$\x60]|${contents})*\)`,
    String.raw`\$\{(?:[^{}'"\\$\x60]|${contents})*\}`,
  ];
}
const arithmeticAtom = String.raw`(?:[^()'"\\$\x60]|${singleQuote}|${quoted(expansions)}|${expansions.join("|")})`;
const arithmetic = String.raw`\(\((?:${arithmeticAtom}|\(${arithmeticAtom}*\))*\)\)`;
const arithmeticExpansion = String.raw`\$${arithmetic}`;
const word = String.raw`(?:[^ \t\r\n;&|()<>'"\\$\x00\x60]|${singleQuote}|${quoted([...expansions, arithmeticExpansion])}|${arithmeticExpansion}|${expansions.join("|")})+`;
const redirect = String.raw`(?:&>>?|[0-9]*(?:<<<|>>|<>|<&|>&|>\||[<>]))`;
const functionHead = String.raw`[A-Za-z_][A-Za-z0-9_]*[ \t]*\([ \t]*\)`;
const wordMarker = "__shell_word__";
const lexTemplate = sqlString(
  String.raw`#[^\r\n]*|${redirect}[ \t]*${wordMarker}|[0-9]*<<-?|${functionHead}|${arithmetic}|\(\(|${wordMarker}|\r?\n|&&|\|\||\|&|[^ \t]`
);
const lex = `replaceAll(${lexTemplate}, ${sqlString(wordMarker)}, ${sqlString(word)})`;
const unsupportedToken = sqlString(
  String.raw`^(?:[0-9]*<<-?|${functionHead}|\(\(|[<>'"\\$\x00\x60])$`
);
const ignoredToken = sqlString(`^(?:#|${redirect}|${continuation}$)`);
const separators = `[';', '&', '&&', '|', '||', '|&', '\\n', '\\r\\n', '(', ')']`;
const introducers = `['do', 'if', 'then', 'else', 'elif', '!']`;
const preparation = `['cd', 'pushd', 'set', 'export', 'source', '.', 'true', '[',
  'echo', 'printf', 'mkdir', 'rm', 'cp', 'mv', 'touch', 'chmod', 'date', 'ls', 'pwd']`;
const loops = `['for', 'while', 'until']`;
const unsupportedHead = `['case', 'select', 'function', 'coproc']`;

const boundary = String.raw`\x00`;
const token = String.raw`[^\x00]+`;
const operand = `${token}${boundary}`;
const assignment = String.raw`[A-Za-z_][A-Za-z0-9_]*\+?=[^\x00]*`;
const commandChars = String.raw`[A-Za-z0-9_./+@~:\[\]-]`;
const literalCommand = sqlString(
  `^(?:${commandChars}|'${commandChars}*'|"${commandChars}*"|\\\\${commandChars}|${continuation})+$`
);
const literalDecorations = sqlString(String.raw`${continuation}|['"\\]`);
const assignmentStart = sqlString("^([A-Za-z_][A-Za-z0-9_]*)=");
const scalarVariable = String.raw`\$(?:[A-Za-z_][A-Za-z0-9_]*|\{[A-Za-z_][A-Za-z0-9_]*\})`;
const pathSuffix = `/${commandChars}+`;
const expandedPath = sqlString(
  `^(?:(?:${scalarVariable}|"${scalarVariable}")${pathSuffix}|"${scalarVariable}${pathSuffix}")$`
);
const pathExpansion = sqlString(`^"?${scalarVariable}"?|"$`);
const aliasWord = sqlString(`^(?:${scalarVariable}|"${scalarVariable}")$`);
const aliasName = sqlString("[A-Za-z_][A-Za-z0-9_]*");
const emptyAliases = "CAST(map(), 'Map(String, String)')";
const safeOption = sqlString(String.raw`^(?:'-[^'\x00]*'|"-[^"\\$\x00\x60]*")$`);

function literalWords(words: string) {
  return `arrayMap(w -> multiIf(match(w, ${literalCommand}), coalesce(nullIf(replaceRegexpAll(w, ${literalDecorations}, ''), ''), w),
    match(w, ${expandedPath}), replaceRegexpAll(w, ${pathExpansion}, ''),
    match(w, ${safeOption}), substring(w, 2, length(w) - 2), w), ${words})`;
}

type Options = {
  shortFlags?: string;
  shortValues?: string;
  longFlags?: string;
  longValues?: string;
  optionalLongValues?: string;
  extra?: string;
};

function options({
  shortFlags,
  shortValues,
  longFlags,
  longValues,
  optionalLongValues,
  extra,
}: Options) {
  const patterns: string[] = [];
  if (shortFlags) patterns.push(`-[${shortFlags}]+${boundary}`);
  if (shortValues) {
    const flags = shortFlags ? `[${shortFlags}]*` : "";
    patterns.push(`-${flags}[${shortValues}](?:${boundary})?${operand}`);
  }
  if (longFlags) patterns.push(`--(?:${longFlags})${boundary}`);
  if (longValues)
    patterns.push(`--(?:${longValues})(?:=[^\\x00]*${boundary}|${boundary}${operand})`);
  if (optionalLongValues) patterns.push(`--(?:${optionalLongValues})(?:=[^\\x00]*)?${boundary}`);
  if (extra) patterns.push(`${extra}${boundary}`);
  return patterns.length ? `(?:${patterns.join("|")})*` : "";
}

function wrapper(name: string, flags: Options = {}) {
  return `(?:[A-Za-z0-9_./+@~-]*/)?${name}${boundary}${options(flags)}`;
}

const endOfOptions = `(?:--${boundary})?`;
const timeout = wrapper("timeout", {
  shortFlags: "v",
  shortValues: "ks",
  longFlags: "foreground|preserve-status|verbose",
  longValues: "kill-after|signal",
});
const nice = wrapper("nice", { shortValues: "n", longValues: "adjustment", extra: "-[+-]?[0-9]+" });
const env = wrapper("env", {
  shortFlags: "iv",
  shortValues: "aCuP",
  longFlags: "ignore-environment|debug|list-signal-handling",
  longValues: "argv0|chdir|env0-from|unset",
  optionalLongValues: "block-signal|default-signal|ignore-signal",
  extra: "-",
});
const time = wrapper("time", {
  shortFlags: "apqv",
  shortValues: "fo",
  longFlags: "append|portability|quiet|verbose",
  longValues: "format|output",
});
const flock = wrapper("flock", {
  shortFlags: "sxunoF",
  shortValues: "wE",
  longFlags: "shared|exclusive|unlock|nonblock|close|no-fork|verbose",
  longValues: "timeout|conflict-exit-code",
});
const lock = `(?:[^-\\x00][^\\x00]*|-)${boundary}`;
const flockFile = `(?:${flock}${lock}|${flock}--${boundary}${operand})`;
const literalDuration = String.raw`(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?[smhd]?`;
const quotedDuration = String.raw`"(?:${variable}|\$\{[^\x00]*\}|\$\([^\x00]*\)|${backticks})"`;
const duration = `(?:${literalDuration}|${quotedDuration})${boundary}`;
const shellFlags = "abefhilkmnptuvxBCEHPT";
const shell = wrapper("(?:bash|sh)", {
  shortFlags: shellFlags,
  shortValues: "oO",
  longFlags: "login|noprofile|norc|posix|restricted|verbose|xtrace",
  longValues: "init-file|rcfile",
});
const shellProgram = `${shell}-[${shellFlags}]*c[${shellFlags}]*${boundary}`;
const prefixes = `(?:${[
  `${assignment}${boundary}`,
  `!${boundary}`,
  `${timeout}${endOfOptions}${duration}`,
  `${nice}${endOfOptions}`,
  `${wrapper("nohup")}${endOfOptions}`,
  `${env}${endOfOptions}(?:(?:${assignment}|'${assignment}'|"${assignment}")${boundary})*`,
  `${time}${endOfOptions}`,
  flockFile,
  `${wrapper("command", { shortFlags: "p" })}${endOfOptions}`,
  `${shell}${endOfOptions}`,
  `${wrapper("exec", { shortFlags: "cl", shortValues: "a" })}${endOfOptions}`,
].join("|")})*`;
const directCommand = String.raw`([A-Za-z0-9_./+@~:\[]${commandChars}*)${boundary}([\s\S]*)`;
const simple = sqlString(`^${prefixes}${directCommand}`);
const withPrograms = sqlString(
  `^${prefixes}(?:(?:${flockFile}(?:-c|--command)(?:=|${boundary})|${shellProgram})(${token})${boundary}|` +
    `${env}(?:-[iv]*S(?:${boundary})?|--split-string(?:=|${boundary}))(${token})${boundary}([\\s\\S]*)|` +
    `${directCommand})`
);
const skippedName = `arrayConcat(['timeout', 'nice', 'nohup', 'env', 'time', 'flock', 'command', 'exec', 'bash', 'sh'],
  ${loops}, ${unsupportedHead}, ['do', 'done', 'if', 'then', 'else', 'elif', 'fi', 'esac', 'in', '[[', '~'])`;
const tailOptions = options({
  shortFlags: "qvz",
  shortValues: "cn",
  longFlags: "quiet|silent|verbose|zero-terminated|retry",
  longValues: "bytes|lines|max-unchanged-stats|sleep-interval",
  extra: "[+-][0-9]+",
});
const tailWaits = sqlString(
  `^${tailOptions}(?:-[qvz]*[fF][qvzfF]*(?:[cn](?:[0-9]+)?)?${boundary}|--follow(?:=${token})?${boundary}|--pid(?:=|${boundary})${operand})`
);

const quickHead = String.raw`^[ \t]*(?:cd[ \t]+[A-Za-z0-9_./+@~-]+[ \t]*&&[ \t]*)?([A-Za-z0-9_./+@~:][A-Za-z0-9_./+@~:-]*)`;
const commandDelimiter = String.raw`[;&|<>\r\n]`;
const completeQuickCommand = sqlString(
  String.raw`${quickHead}(?:${commandDelimiter}|[ \t]+(?:[^ \t(]|$)|$)`
);
const clippedQuickCommand = sqlString(
  String.raw`${quickHead}(?:${commandDelimiter}|[ \t]+[^ \t(])`
);

const envWord = String.raw`(?:[^ \t\r\n'"\\\x00]|${singleQuote}|${quoted([escaped])}|${escaped})+`;
const envLex = sqlString(String.raw`#[\s\S]*|${envWord}|[^ \t\r\n]`);
const staticSingleProgram = sqlString(`^${singleQuote}$`);
const staticDoubleProgram = sqlString(`^${quoted([String.raw`\\["\\$\x60\n]`])}$`);
const removeProgramEscapes = sqlString(String.raw`\\(["\\$\x60])`);
const malformedSplitWord = sqlString(String.raw`^['"\\\x00]$`);

function staticProgram(raw: string) {
  return `(match(${raw}, ${staticSingleProgram}) OR match(${raw}, ${staticDoubleProgram}) OR match(${raw}, ${literalCommand}))`;
}

function programText(raw: string) {
  const inner = `substring(${raw}, 2, greatest(toInt64(length(${raw})) - 2, 0))`;
  return `multiIf(match(${raw}, ${staticSingleProgram}), ${inner},
    match(${raw}, ${staticDoubleProgram}),
      replaceRegexpAll(replaceAll(${inner}, ${sqlString("\\\n")}, ''), ${removeProgramEscapes}, '\\\\1'),
    match(${raw}, ${literalCommand}), ${raw}, '')`;
}

function bind(name: string, value: string, result: string) {
  return `arrayMap(${name} -> ${result}, [${value}])[1]`;
}

function commandName(head: string, args?: string) {
  return bind(
    "basename",
    `arrayElement(splitByChar('/', ${head}), -1)`,
    `multiIf(has(${skippedName}, basename), '', basename = 'task', 'task (shell)',
      ${args ? `basename = 'tail' AND match(${args}, ${tailWaits}), 'tail (waiting)', ` : ""}basename)`
  );
}

function simpleCommand(words: string, explicitPrograms: boolean): string {
  const joined = `concat(arrayStringConcat(${literalWords(words)}, char(0)), char(0))`;
  if (!explicitPrograms)
    return bind(
      "direct",
      `extractGroups(${joined}, ${simple})`,
      commandName("direct[1]", "direct[2]")
    );
  return bind(
    "fields",
    `extractGroups(${joined}, ${withPrograms})`,
    `multiIf(
    notEmpty(fields[1]), ${classify(programText("fields[1]"), "0", false)},
    notEmpty(fields[2]), ${bind(
      "splitWords",
      `extractAll(${programText("fields[2]")}, ${envLex})`,
      `if(NOT ${staticProgram("fields[2]")} OR arrayExists(w -> match(w, ${malformedSplitWord}), splitWords), '',
        ${simpleCommand("arrayConcat(['env'], arrayFilter(w -> NOT startsWith(w, '#'), splitWords), splitByChar(char(0), fields[3]))", false)})`
    )},
    ${commandName("fields[4]", "fields[5]")})`
  );
}

function resolvedParts(tokens: string) {
  const parts = `arraySplit(w -> has(${separators}, w), ${tokens})`;
  const isolated = `arrayFilter(w -> NOT has(${separators}, w) AND NOT match(w, ${ignoredToken}), words)`;
  const uncertain = `(state.2 OR words[1] IN ('(', '|', '|&', '||', '&') OR
    part[1] = 'if' OR has(${loops}, part[1]))`;
  const assignments = "if(part[1] = 'export', arraySlice(part, 2), part)";
  const update = bind(
    "assignments",
    assignments,
    `if(arrayAll(w -> match(w, ${assignmentStart}), assignments),
        arrayFold((aliases, w) -> ${bind(
          "variableName",
          `extract(w, ${assignmentStart})`,
          bind(
            "assignedValue",
            "substring(w, length(variableName) + 2)",
            `mapUpdate(aliases, map(variableName, if(NOT branch AND match(assignedValue, ${literalCommand}),
              replaceRegexpAll(assignedValue, ${literalDecorations}, ''), '')))`
          )
        )}, assignments, state.1),
      state.1)`
  );
  return `tupleElement(arrayFold((state, words) -> ${bind(
    "part",
    isolated,
    bind(
      "branch",
      uncertain,
      `(${update}, branch,
        arrayPushBack(state.3, arrayMap(w -> if(match(w, ${aliasWord}),
          coalesce(nullIf(arrayElement(state.1, extract(w, ${aliasName})), ''), w), w), part)))`
    )
  )}, ${parts}, (${emptyAliases}, toUInt8(0), CAST([], 'Array(Array(String))'))), 3)`;
}

function commandSegments(tokens: string, explicitPrograms: boolean) {
  const body = `arraySlice(part, arrayFirstIndex(w -> NOT has(${introducers}, w), arrayPushBack(part, '')))`;
  return `arrayMap(part -> ${bind(
    "body",
    body,
    `(part[1], ${simpleCommand("body", explicitPrograms)}, body[1])`
  )}, ${resolvedParts(tokens)})`;
}

function firstCommand(segments: string, truncated: string) {
  const phases = "state.1";
  const outerBody = `NOT has(arrayPopBack(${phases}), toUInt8(0))`;
  const enterBody = `arrayPushBack(arrayPopBack(${phases}), toUInt8(1))`;
  const label = "state.2";
  const first = "state.3";
  const meaningful = `if(has(${preparation}, part.2), '', part.2)`;
  const bodyName = `multiIf(part.2 IN ('sleep', 'wait loop'), 'wait loop', notEmpty(${label}), ${label}, ${meaningful})`;
  const recordPreparation = `if(empty(state.4) AND has(${preparation}, part.2) AND
    (NOT has(${phases}, toUInt8(0)) OR (part.1 = 'do' AND ${outerBody})), part.2, state.4)`;
  return bind(
    "result",
    `arrayFold((state, part) -> ${bind(
      "fallback",
      recordPreparation,
      `multiIf(notEmpty(${first}) OR ${label} = 'wait loop', state,
      has(${unsupportedHead}, part.1), (${phases}, ${label}, 'Other shell text', fallback),
      has(${loops}, part.1), (arrayPushBack(${phases}, toUInt8(0)), ${label}, ${first}, fallback),
      part.1 = 'done' AND notEmpty(${phases}),
        (arrayPopBack(${phases}), if(length(${phases}) = 1, '', ${label}), if(length(${phases}) = 1, ${label}, ${first}), fallback),
      part.1 = 'do' AND notEmpty(${phases}) AND arrayElement(${phases}, -1) = 0,
        (if(has(${loops}, part.3), arrayPushBack(${enterBody}, toUInt8(0)), ${enterBody}),
          if(${outerBody}, ${bodyName}, ${label}), ${first}, fallback),
      empty(${phases}), (${phases}, ${label}, ${meaningful}, fallback),
      NOT has(${phases}, toUInt8(0)), (${phases}, ${bodyName}, ${first}, fallback),
      state)`
    )}, ${segments}, (CAST([], 'Array(UInt8)'), '', '', ''))`,
    `multiIf(notEmpty(result.3), result.3, notEmpty(result.2), result.2,
      ${truncated}, '', result.4)`
  );
}

function firstUnsupportedToken(tokens: string, truncated: string) {
  const previous = `if(i = 1, ';', ${tokens}[i - 1])`;
  const groupDepths = `arrayCumSum(arrayMap(w -> toInt32(multiIf(w = '(', 1, w = ')', -1, 0)), ${tokens}))`;
  const testDepths = `arrayCumSum(arrayMap(w -> toInt32(multiIf(w = '[[', 1, w = ']]', -1, 0)), ${tokens}))`;
  return bind(
    "groupDepths",
    groupDepths,
    `arrayFirstIndex((w, i, groups, tests) -> match(w, ${unsupportedToken}) OR
      (w = '(' AND (tests > 0 OR (NOT ${truncated} AND groupDepths[-1] != 0) OR NOT
        has(arrayConcat(${separators}, ${introducers}, ['while', 'until']), ${previous}))) OR
      (w = ')' AND (tests > 0 OR groups < 0)),
      ${tokens}, arrayEnumerate(${tokens}), groupDepths, ${testDepths})`
  );
}

function classify(text: string, truncated: string, explicitPrograms: boolean): string {
  return bind(
    "shellText",
    text,
    bind(
      "tokens",
      `extractAll(shellText, ${lex})`,
      bind(
        "completeTokens",
        `if(${truncated} AND endsWith(shellText, tokens[-1]), arrayPopBack(tokens), tokens)`,
        bind(
          "stop",
          firstUnsupportedToken("completeTokens", truncated),
          firstCommand(
            commandSegments(
              "if(stop = 0, completeTokens, arraySlice(completeTokens, 1, stop - 1))",
              explicitPrograms
            ),
            truncated
          )
        )
      )
    )
  );
}

/** Classifies a bounded ClickHouse String and its clipping flag. */
export function shellCommandSql(text: string, clipped: string): string {
  const input = `if(position(${text}, char(0)) = 0, ${text}, '')`;
  const quick = bind(
    "candidate",
    commandName(
      `if(${clipped}, extract(shellInput, ${clippedQuickCommand}), extract(shellInput, ${completeQuickCommand}))`
    ),
    `if(has(${preparation}, candidate) OR candidate = 'tail', '', candidate)`
  );
  const misses = "if(empty(quickName) AND notEmpty(shellInput), [shellInput], [])";
  return bind(
    "shellInput",
    input,
    bind(
      "quickName",
      quick,
      `coalesce(nullIf(quickName, ''),
        nullIf(arrayMap(slowInput -> ${classify("slowInput", clipped, true)}, ${misses})[1], ''),
        'Other shell text')`
    )
  );
}
