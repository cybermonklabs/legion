import { IssueStatus } from "../forms/IssueStatus";
import { PriorityMark } from "../forms/Priority";
import type { UrgencyLevel } from "../forms/types";
import { CONTROL_FACE } from "../ui/control-size";
import { Icon } from "../ui/Icon";
import { Sign } from "../ui/Sign";
import { useTooltipsOn } from "../ui/TooltipsOff";
import type { CardHeaderMarks, CardHeaderPriority, Palette } from "./card-head-data";
import { type Drawn, ListButton, MUTED } from "./card-head-drawn";

const AFTER_MARK =
  "md:@max-card-head-tight/cardhead:-ml-1 md:any-pointer-coarse:[&_button]:before:left-0 md:any-pointer-coarse:[&_button]:before:translate-x-0";

const SOURCE = {
  app: { line: "text-ink-muted", link: "text-link hover:text-link-hover" },
  page: {
    line: "text-page-quiet",
    link: "text-page-ink max-xl:any-pointer-coarse:py-inline-link-padding",
  },
} as const;

export function PriorityPlace({
  afterMark,
  marks,
  palette,
  priority,
}: {
  readonly afterMark: boolean;
  readonly marks: CardHeaderMarks;
  readonly palette: Palette;
  readonly priority: CardHeaderPriority;
}) {
  const { chevron, description, level, list, source, waits } = priority;
  const sourceLook = SOURCE[palette ?? "app"];
  return (
    <span
      {...marks.priority}
      className={`inline-flex shrink-0 md:-ml-2 ${afterMark ? AFTER_MARK : ""} ${source === undefined ? "md:-mr-2 md:@max-card-head-tight/cardhead:-mr-1" : ""}`}
      data-place="priority"
    >
      <span
        {...marks.list}
        aria-busy={waits || undefined}
        className={`inline-flex min-w-0 shrink-0 items-center ${waits ? "opacity-60" : ""}`}
      >
        <ListButton list={list} palette={palette}>
          <span
            className={`inline-flex min-w-0 items-center gap-1 text-sm font-semibold whitespace-nowrap ${level === null ? MUTED : "text-page-ink"}`}
          >
            {level === null ? (
              <span aria-label="No priority" className="inline-flex shrink-0" role="img">
                <PriorityMark level={level} />
              </span>
            ) : (
              <>
                <PriorityMark level={level} />
                <span {...marks.level}>{`P${level}`}</span>
              </>
            )}
            {chevron ? (
              <span className="-mr-1 max-md:hidden @max-card-head-tight/cardhead:hidden">
                <Icon name="chevron-down" />
              </span>
            ) : null}
          </span>
        </ListButton>
        {source === undefined ? null : (
          <span
            {...marks.source}
            className={`ml-1 min-w-0 text-sm wrap-anywhere ${sourceLook.line}`}
          >
            {` · ${source.word} `}
            <a
              {...marks.sourceLink}
              className={`underline wrap-anywhere ${sourceLook.link}`}
              data-design-dense={palette === "page" ? "" : undefined}
              data-design-focus=""
              href={source.href}
              onClick={source.onFollow}
            >
              {source.issueKey}
            </a>
          </span>
        )}
        {description === undefined ? null : (
          <span className="sr-only" id={description.id}>
            {description.words}
          </span>
        )}
      </span>
    </span>
  );
}

const URGENCY_TONE: Readonly<Record<UrgencyLevel, string>> = {
  blocking: "text-page-failed",
  high: "text-page-ink",
  low: MUTED,
  medium: MUTED,
};

const URGENCY_WORD: Readonly<Record<UrgencyLevel, string>> = {
  blocking: "Blocking",
  high: "High",
  low: "Low",
  medium: "Medium",
};

export function UrgencyPlace({ marks, urgency }: Pick<Drawn, "marks" | "urgency">) {
  if (urgency === undefined) return null;
  const word = URGENCY_WORD[urgency];
  return (
    <span
      {...marks.urgency}
      aria-label={`Urgency: ${word}`}
      className={`inline-flex ${CONTROL_FACE} shrink-0 items-center text-xs font-semibold ${URGENCY_TONE[urgency]}`}
      data-place="urgency"
      role="img"
    >
      {word}
    </span>
  );
}

export function StatusPlace({ marks, status }: Pick<Drawn, "marks" | "status">) {
  if (status === undefined) return null;
  const { issue, record } = status;
  return (
    <span
      {...marks.status}
      className="inline-flex shrink-0 items-center gap-2 text-xs font-semibold @max-card-head-tight/cardhead:gap-1"
      data-place="status"
    >
      {issue === undefined ? null : <IssueStatus marks={marks.issueStatus} {...issue} />}
      {record === undefined ? null : <span {...marks.record}>{record}</span>}
    </span>
  );
}

export function RepliedPlace({ marks, replied }: Pick<Drawn, "marks" | "replied">) {
  return replied === undefined ? null : (
    <span
      {...marks.replied}
      className={`max-w-[40%] min-w-0 truncate text-xs ${MUTED}`}
      data-place="replied"
      title={`${replied} replied`}
    >
      <span className="md:@max-card-head-replied-word/cardhead:sr-only">{`${replied} replied`}</span>
      <span
        aria-hidden="true"
        className="hidden size-5 items-center justify-center md:@max-card-head-replied-word/cardhead:inline-flex"
      >
        <Sign sign="agent" />
      </span>
    </span>
  );
}

const SIGN_ONLY_UNDER = {
  "22rem": "@max-[22rem]/cardhead:sr-only",
  "30rem": "@max-[30rem]/cardhead:sr-only",
} as const;

export function KindPlace({ compactKind, kind, marks, phone, place }: Drawn) {
  const tooltips = useTooltipsOn();
  if (kind === undefined) return null;
  const under = place === "pane" ? undefined : kind.signOnlyUnder;
  const wordLook = !phone
    ? "@max-card-head-kind-word/cardhead:sr-only"
    : compactKind
      ? "sr-only"
      : under === undefined
        ? undefined
        : SIGN_ONLY_UNDER[under];
  return (
    <span className="-col-start-2 row-start-1 flex self-center justify-self-end">
      <span
        {...marks.kind}
        className={`inline-flex ${CONTROL_FACE} shrink-0 items-center gap-2 text-xs font-normal whitespace-nowrap @max-card-head-tight/cardhead:gap-1 ${MUTED}`}
        data-place="kind"
        title={tooltips && (compactKind || !phone) ? kind.word : undefined}
      >
        <span
          {...marks.glyph}
          aria-hidden="true"
          className="inline-flex size-5 shrink-0 items-center justify-center rounded-md border border-page-hair text-xs font-semibold"
          data-kind-mark=""
        >
          <Sign sign={kind.sign} />
        </span>
        <span {...marks.kindWord} className={wordLook} data-kind-word="">
          {kind.word}
        </span>
      </span>
    </span>
  );
}
