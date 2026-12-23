export type AskWindow = {
  from: string;
  to: string;
  source: "question" | "request" | "default" | "historical";
  bindingUsed: boolean;
};

const day = 86_400_000;
const hour = 3_600_000;
const units = { minute: 60_000, hour, day, week: 7 * day } as const;
const quantities: Record<string, number> = {
  a: 1,
  an: 1,
  one: 1,
  two: 2,
  three: 3,
  four: 4,
  five: 5,
  six: 6,
  seven: 7,
  eight: 8,
  nine: 9,
  ten: 10,
  twelve: 12,
  twenty: 20,
  "twenty-four": 24,
};
const month =
  "(?:Jan(?:uary)?|Feb(?:ruary)?|Mar(?:ch)?|Apr(?:il)?|May|Jun(?:e)?|Jul(?:y)?|Aug(?:ust)?|Sep(?:tember)?|Oct(?:ober)?|Nov(?:ember)?|Dec(?:ember)?)";
const isoDay = "\\d{4}-\\d{2}-\\d{2}";
const calendarDate = `(?:${isoDay}(?:T\\d{2}:\\d{2}(?::\\d{2}(?:\\.\\d{1,3})?)?(?:Z|[+-]\\d{2}:\\d{2}))?|${month}\\s+\\d{1,2}(?:,)?\\s+\\d{4})`;

function utcInstant(text: string) {
  return Date.parse(/^\d{4}-\d{2}-\d{2}T/.test(text) ? text : `${text} UTC`);
}

function window(from: number, to: number, source: AskWindow["source"]): AskWindow | undefined {
  if (!Number.isFinite(from) || !Number.isFinite(to) || to <= from) return;
  return {
    from: new Date(from).toISOString(),
    to: new Date(to).toISOString(),
    source,
    bindingUsed: false,
  };
}

export function resolveAskWindow(
  input: { question: string; from?: string; to?: string },
  now = new Date()
): AskWindow {
  const { question } = input;
  const to = input.to ? Date.parse(input.to) : now.getTime();
  const utcMidnight = Math.floor(to / day) * day;
  const sinceClock =
    /\bsince\s+(\d{1,2}):(\d{2})(?::(\d{2}))?(?:\s+UTC)?(?:\s+(today|yesterday))?\b/i.exec(
      question
    );
  if (sinceClock) {
    const [, hourText, minuteText, secondText, dayText] = sinceClock;
    const h = Number(hourText),
      m = Number(minuteText),
      s = Number(secondText ?? 0);
    const start =
      utcMidnight -
      (dayText?.toLowerCase() === "yesterday" ? day : 0) +
      h * hour +
      m * 60_000 +
      s * 1000;
    const explicit = h < 24 && m < 60 && s < 60 && window(start, to, "question");
    if (explicit) return explicit;
  }
  const between = new RegExp(
    `\\b(?:between|from)\\s+(${calendarDate})\\s+(and|to|through|until)\\s+(${calendarDate})`,
    "i"
  ).exec(question);
  if (between?.[1] && between[3]) {
    const inclusiveDay =
      between[2]?.toLowerCase() === "through" && !/^\d{4}-\d{2}-\d{2}T/.test(between[3]);
    const explicit = window(
      utcInstant(between[1]),
      utcInstant(between[3]) + (inclusiveDay ? day : 0),
      "question"
    );
    if (explicit) return explicit;
  }
  const dated = new RegExp(`\\b(since|on)\\s+(${calendarDate})`, "i").exec(question);
  if (dated?.[2]) {
    const start = utcInstant(dated[2]);
    const explicit = window(start, dated[1]?.toLowerCase() === "on" ? start + day : to, "question");
    if (explicit) return explicit;
  }
  const relative =
    /\b(?:last|past|previous)\s+(?:(\d+(?:\.\d+)?|[a-z-]+)\s+)?(minute|hour|day|week)s?\b/i.exec(
      question
    );
  if (relative?.[2]) {
    const quantity = relative[1]?.toLowerCase();
    const size = quantity ? (quantities[quantity] ?? Number(quantity)) : 1;
    const explicit = window(
      to - size * units[relative[2].toLowerCase() as keyof typeof units],
      to,
      "question"
    );
    if (explicit) return explicit;
  }
  if (/\byesterday\b/i.test(question))
    return {
      from: new Date(utcMidnight - day).toISOString(),
      to: new Date(utcMidnight).toISOString(),
      source: "question",
      bindingUsed: false,
    };
  if (/\btoday\b/i.test(question)) {
    const explicit = window(utcMidnight, to, "question");
    if (explicit) return explicit;
  }
  const supplied = input.from && window(Date.parse(input.from), to, "request");
  if (supplied) return supplied;
  const historical =
    /\bhistorical(?:ly)?\b|\bcomparab\w*\b|\bwhen\b[^?\n]*(?:finish|done|complete)\b|\blikely\s+to\s+(?:finish|be done)\b|\b[0-9a-f]{7,40}\b/i.test(
      question
    );
  return {
    from: new Date(to - (historical ? 90 : 1) * day).toISOString(),
    to: new Date(to).toISOString(),
    source: historical ? "historical" : "default",
    bindingUsed: false,
  };
}

export function modelAskWindow(value: unknown, question: string, current: AskWindow): AskWindow {
  if (
    current.source === "question" ||
    !/\b(?:since|between|until|through|past|last|previous|hours?|days?|weeks?|months?|UTC)\b/i.test(
      question
    )
  )
    return current;
  if (
    !value ||
    typeof value !== "object" ||
    !("from" in value) ||
    !("to" in value) ||
    typeof value.from !== "string" ||
    typeof value.to !== "string"
  )
    return current;
  const utc = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,3})?Z$/;
  if (!utc.test(value.from) || !utc.test(value.to))
    throw new Error("Supply the question's time range as ordered UTC ISO timestamps.");
  const explicit = window(Date.parse(value.from), Date.parse(value.to), "question");
  if (!explicit) throw new Error("Supply the question's time range as ordered UTC ISO timestamps.");
  return explicit;
}
