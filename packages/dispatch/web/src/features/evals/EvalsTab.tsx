import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useMemo, useState } from "react";
import { Link } from "react-router-dom";

import {
  type EvalKind,
  evalsLayoutViewQuery,
  evalsViewQuery,
  legionDaemonQuery,
  projectDeliverySettingsQuery,
} from "../../api/queries";
import type { EvalLayoutResponse, EvalListResponse } from "../../api/types";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkText } from "../../theme/shell-classes";
import { buildProjectPath } from "../refs/page-routes";
import { type BoxView, cardViewsOf } from "./boxViews";
import { EvalPanelHost } from "./EvalPanel";
import { EvalsHeader } from "./EvalsHeader";
import { EvalsSection } from "./EvalsSection";
import { type EvalsUrlState, useEvalsUrlState } from "./evals-url";
import { bootWorkMayRun, firstScreenDrawn, releaseFirstPaint, releaseJobLists } from "./firstPaint";
import type * as Later from "./laterSections";
import { LAYOUT_KINDS } from "./layoutViews";
import { keepLogged } from "./logged";
import { SectionBox } from "./sectionBoxes";
import type { LaterSectionId } from "./sectionCharts";
import { SectionDrawing, useChartsDrawn, useHoldDraw } from "./sectionDraw";
import { SectionColumn } from "./sectionLayout";
import { TargetCards } from "./TargetCards";
import { TimelineSection } from "./TimelineSection";
import { narrowingQuery, useSettledSearch, useTimelineUrlState } from "./timeline-url";
import { useUnservedViews } from "./unserved";
import { useDrawnMark } from "./useDrawnMark";
import { brushDays, useTabScopes } from "./useEvalsScope";
import type { EvalsScope, EvalsViewSelect, EvalsViewState } from "./useEvalsViews";
import type { LayoutViewSelect } from "./useLayoutViews";

/** One section of the tab: what it is, its heading, the kinds of eval it reads, what it keeps
 *  of each page of their views (all of it where absent), and whether no eval it draws is narrowed
 *  by the facets (plan D3). */
interface Section {
  readonly id: "cards" | "timeline" | LaterSectionId;
  readonly title: string;
  readonly kinds: readonly EvalKind[];
  readonly select?: EvalsViewSelect & LayoutViewSelect;
  readonly windowOnly?: boolean;
}

/** The tab's sections, in the order dispatch://INFRA-2918/spec R2 sets: the target cards, the
 *  Legion measures, CI health, deploys and lead time, the merge timeline, and then every eval the
 *  project's agents and jobs log. Each reads the views of its kinds: the target cards the delivery
 *  and the Legion evals (plan D3), the Deploys and lead time section the same delivery view as the
 *  cards, the merge timeline none, since it reads a view of its own once it is opened (spec R13),
 *  and the Logged section every view the tab reads, since a logged eval may be of any kind (plan
 *  D7). No facet narrows a Legion or a CI eval (plan D7a). */
const SECTIONS: readonly Section[] = [
  { id: "cards", title: "Target cards", kinds: ["delivery", "legion"] },
  { id: "legion", title: "Legion measures", kinds: ["legion"], windowOnly: true },
  { id: "ci", title: "CI health", kinds: ["ci"], windowOnly: true },
  { id: "deploys", title: "Deploys and lead time", kinds: ["delivery"] },
  { id: "timeline", title: "Merge timeline", kinds: [] },
  {
    id: "logged",
    title: "Logged",
    kinds: ["delivery", "legion", "ci", "experiment"],
    select: keepLogged,
  },
];

/** The sections a project's sources show (spec R5, R19): the Legion evals only where it has a
 *  Legion daemon, and the delivery and CI evals only where its delivery is on, each section with
 *  the views of the kinds it shows and none with no kind left, but the merge timeline, which reads
 *  no evals view. */
function sectionsOf(legion: boolean, delivery: boolean): Section[] {
  const shown = (kind: EvalKind) =>
    kind === "experiment" || (kind === "legion" ? legion : delivery);
  return SECTIONS.flatMap((section) => {
    const kinds = section.kinds.filter(shown);
    return section.id === "timeline" || kinds.length > 0 ? [{ ...section, kinds }] : [];
  });
}

/** The one section of a project with every source missing (spec R19): the Logged section, its
 *  view of the experiment evals open, since an experiment is no source's. It draws under the line
 *  naming the settings once it holds an eval; a logged eval of another kind is in that kind's
 *  view, which the tab does not open, so it shows nowhere. */
const LOGGED_ALONE: readonly Section[] = sectionsOf(false, false).filter(
  (section) => section.id === "logged"
);

/** The line the header shows for a project with no delivery settings (spec R5, plan D3):
 *  "Delivery: not set up", linking to the project's settings, where its delivery is set up
 *  (dispatch://INFRA-978); or, where every source is missing (`everySource`: no Legion daemon, and
 *  no settings row or delivery off), one line naming both settings, each linked, the daemon's on
 *  the Settings page. */
function MissingSources({
  everySource,
  project,
}: {
  everySource: boolean;
  project: string;
}): ReactNode {
  const settings = buildProjectPath({ kind: "settings", project });
  return (
    <p className={`text-sm ${textMutedOnCanvas}`} data-missing-sources>
      {everySource ? (
        <>
          Nothing to show yet: set this project's{" "}
          <Link className={linkText} to="/settings">
            Legion daemon
          </Link>{" "}
          or its{" "}
          <Link className={linkText} to={settings}>
            delivery settings
          </Link>
          .
        </>
      ) : (
        <Link className={linkText} to={settings}>
          Delivery: not set up
        </Link>
      )}
    </p>
  );
}

/** The window and compare range of an answer, which are the same in every view of one scope, and
 *  the project's delivery freshness, which only the delivery view answers (null in every other
 *  view, and for a project with no deploy source). */
function headOf(
  answer: EvalListResponse
): Pick<EvalListResponse, "window" | "compare" | "delivery_freshness"> {
  return {
    compare: answer.compare,
    delivery_freshness: answer.delivery_freshness,
    window: answer.window,
  };
}

/** The window and compare range of a layout view's answer: the two a header reads of it. */
function layoutHeadOf(answer: EvalLayoutResponse): Pick<EvalLayoutResponse, "window" | "compare"> {
  return { compare: answer.compare, window: answer.window };
}

/** The header, naming the days of the first answer any of the tab's views gives, the freshness
 *  line of the delivery view's `delivery_freshness`, read at that view's last answer (plan D2),
 *  and, where the project has a Legion daemon (`daemon`), its daemon's newest read beside it (plan
 *  D23), from a view of its own the header opens with the evals views. It reads only each view's
 *  window, compare range and delivery freshness, and the delivery view's answer time, so a delta
 *  of another view that moves none of them renders no header. The layout views answer the days
 *  too, and sooner for the kinds whose evals view is held until the first screen has painted: a
 *  project whose only view is such a kind (every source missing) names its days from them. While
 *  a facet's narrowing waits for its delivery view (`held`, as `useEvalsViews` reads it), the
 *  header reads the held delivery view, so the days and the freshness line keep the last answer's
 *  time until the narrowed view lands. */
function LiveHeader({
  daemon,
  kinds,
  onChange,
  scope,
  state,
}: {
  daemon: boolean;
  kinds: readonly EvalKind[];
  onChange: (next: EvalsUrlState) => void;
  scope: EvalsScope;
  state: EvalsUrlState;
}): ReactNode {
  const narrowing = scope.narrowing ?? "";
  const held = scope.held ?? narrowing;
  const holding = held !== narrowing && kinds.includes("delivery");
  // The same queries while the scope and the kinds stand, as each section's (`useEvalsViews`),
  // the held delivery view's among them while a narrowing waits.
  const queries = useMemo(
    () => [
      ...kinds.map((kind) => ({
        ...evalsViewQuery({ ...scope, kind, offset: 0 }),
        select: headOf,
      })),
      ...(holding
        ? [
            {
              ...evalsViewQuery({ ...scope, kind: "delivery", narrowing: held, offset: 0 }),
              select: headOf,
            },
          ]
        : []),
    ],
    [held, holding, kinds, scope]
  );
  const all = useQueries({ queries });
  const own = all[kinds.indexOf("delivery")];
  const delivery =
    holding && own?.data === undefined && own?.isError !== true ? all[kinds.length] : own;
  const heads = kinds.map((kind, index) => (kind === "delivery" ? delivery : all[index]));
  const layoutQueries = useMemo(
    () =>
      kinds
        .filter((kind) => LAYOUT_KINDS.includes(kind))
        .map((kind) => ({
          ...evalsLayoutViewQuery({ ...scope, kind, offset: 0 }),
          select: layoutHeadOf,
        })),
    [kinds, scope]
  );
  const layouts = useQueries({ queries: layoutQueries });
  const first = (
    heads.find((view) => view?.data !== undefined) ??
    layouts.find((view) => view.data !== undefined)
  )?.data;
  const freshness = delivery?.data?.delivery_freshness;
  return (
    <EvalsHeader
      compare={first?.compare}
      daemon={daemon ? scope.project : undefined}
      freshness={
        delivery === undefined || freshness === undefined || freshness === null
          ? undefined
          : { freshness, readAtMs: delivery.dataUpdatedAt }
      }
      onChange={onChange}
      state={state}
      window={first?.window}
    />
  );
}

/** The code of every section but the target cards (`laterSections.tsx`). */
type LaterSections = typeof Later;
let loadingLaterSections: Promise<LaterSections> | undefined;
/** That code, once it has loaded, so a section mounted after draws from it at once. */
let loadedLaterSections: LaterSections | undefined;

/** Loads the code of every section but the target cards, once: a load that fails is tried again
 *  by the next section that asks. */
function loadLaterSections(): Promise<LaterSections> {
  loadingLaterSections ??= import("./laterSections").then(
    (loaded) => {
      loadedLaterSections = loaded;
      return loaded;
    },
    (error: unknown) => {
      loadingLaterSections = undefined;
      throw error;
    }
  );
  return loadingLaterSections;
}

/**
 * What a section but the target cards draws of its views: its box (`SectionBox`), from the tab's
 * own code, until both its code, which the tab loads only once it has committed its first render,
 * the target cards' among it, and the plan have drawn it; then what that code draws
 * (`LaterSectionContent`), into the box at its size (dispatch://INFRA-2918). So each such
 * section shows its header and its box as soon as its views answer, whether its code has loaded
 * or not, and draws its charts, and runs that code, only when the plan draws it: the plan draws
 * it only once its code is in and every evals view has landed (`useHoldDraw`). The box reads
 * `boxes`, which a layout view answers before the evals view of the kind it covers has been
 * applied; the section it draws reads `views`, the evals views. The code comes in through a state
 * update, not `lazy()`: React commits a Suspense boundary's retry no sooner than 300 ms after the
 * last fallback it showed. A load that fails is thrown from here, as `lazy()` throws it.
 */
function LaterSection({
  boxes,
  id,
  project,
  scope,
  views,
}: {
  boxes: readonly BoxView[];
  id: LaterSectionId;
  project: string;
  scope: EvalsScope;
  views: readonly EvalsViewState[];
}): ReactNode {
  const [code, setCode] = useState(loadedLaterSections);
  const [failure, setFailure] = useState<{ error: unknown }>();
  const drawn = useChartsDrawn();
  useHoldDraw(code === undefined || views.some((view) => view.status === "subscribed"));
  useEffect(() => {
    if (code !== undefined) return;
    let mounted = true;
    void loadLaterSections().then(
      (loaded) => {
        if (mounted) setCode(loaded);
      },
      (error: unknown) => {
        if (mounted) setFailure({ error });
      }
    );
    return () => {
      mounted = false;
    };
  }, [code]);
  if (failure !== undefined) throw failure.error;
  return code !== undefined && drawn ? (
    <code.LaterSectionContent id={id} project={project} scope={scope} views={views} />
  ) : (
    <SectionBox id={id} scope={scope} views={boxes} />
  );
}

/** What a section draws of its views: the target cards their cards, naming the brushed days they
 *  read while the merge timeline's brush is set (`days`), from the views of their kinds, or, while
 *  a kind's evals view is held, from its layout view (`cardViewsOf`); every other section its box,
 *  then what its code, loaded after the cards', draws (`LaterSection`). */
function drawSection(
  id: Exclude<Section["id"], "timeline">,
  project: string,
  scope: EvalsScope,
  delivery: boolean,
  days: { from: string; to: string } | null
): (views: readonly EvalsViewState[], boxes: readonly BoxView[]) => ReactNode {
  if (id === "cards") {
    return (views, boxes) => (
      <TargetCards
        days={days}
        delivery={delivery}
        project={project}
        views={cardViewsOf(views, boxes)}
      />
    );
  }
  return (views, boxes) => (
    <LaterSection boxes={boxes} id={id} project={project} scope={scope} views={views} />
  );
}

/**
 * A project's Evals tab (`/projects/<KEY>/evals`, dispatch://INFRA-2918/spec R1, R2, R3, R5): its
 * one page of numbers, every project's alike, under one header. It is a subscriber: it opens one
 * evals view per kind it shows, all at once, and each section paints from its own as it lands,
 * never waiting for another's (plan D3). In parallel it reads the project's Legion daemon, which
 * decides whether the Legion section and cards show, and whether the header gives the daemon's
 * newest read, whose view (`legion-read`, plan D23) opens with the evals views, and its delivery
 * settings, which decide whether the delivery and CI sections, cards and targets show: with no
 * settings row or delivery off they do not, though Dispatch's eval reads still hold those evals,
 * and with no row the header says delivery is not set up; with no daemon either, every source is
 * missing, and the tab shows one line naming both settings, under which the Logged section draws
 * the project's experiments once its view holds one (`LOGGED_ALONE`).
 * Until each read answers its sections show, so their views are opened with the others rather
 * than after them. The merge timeline opens no view until the reader opens it (spec R13); its
 * brush sets the target cards' days and its Repository facet the repository every number reads
 * (decision 3). Its other facets and its search, which the URL holds whether it is open or not,
 * narrow the delivery view the cards and the Deploys and lead time section read (D7a); the first
 * paint is never narrowed, so a tab opened with one set paints from the unnarrowed delivery view,
 * subscribes the narrowed one only once that view has landed and, where the page opened on the
 * tab, its first screen has painted, so no narrowed read runs beside the first paint (D25), and
 * draws it once it lands (`useTabScopes`). A card's or a chart's
 * title opens the number's panel (plan D12). Where the server does not serve the tab's views, a
 * server of the release before (`useUnservedViews`), each section says so, and the rest of the
 * app works. Its sections draw by one plan (`SectionDrawing`): the target cards, which lead the
 * page, draw their charts with their box, and any other section in the first screen draws its
 * charts in the first paint; each other one draws its header and a box of its drawn size, and
 * its charts after (INFRA-979's ruling (A) on where the first paint ends). Each section but the
 * target cards shows that box from the tab's own code (`SectionBox`); its own code loads once the
 * tab has committed its first render, and draws it when the plan does (`LaterSection`).
 *
 * The compare range a preset's default names moves at each UTC midnight the tab stays open past,
 * with the window the server moves (`useEvalsScope`).
 *
 * The route that draws it opened its first paint's views as the route matched
 * (`EvalsTabRoute`, `holdFirstPaint`); once it has mounted, its own views hold those it opened, and
 * it lets go of the route's hold of them (`releaseFirstPaint`), from an effect, which runs after
 * its sections' own. The CI section's job lists let go of their own views' hold once they draw;
 * while the tab draws no CI section, it lets go of those too (`releaseJobLists`). Where the page's
 * code was loaded when the route matched, the tab mounts in the route's first render, before the
 * route's effect: the route then holds the job lists' views alone, and only while the tab draws
 * the CI section (`holdFirstPaint`). Once its first
 * screen is drawn, the shell's later work, which the page held for the tab, may run
 * (`firstScreenDrawn`), and once every section has drawn, the rest of the page's boot work
 * (`bootWorkMayRun`). The commit in which it first mounts is marked `dispatch:evals-tab`
 * (`MountedMark`), which the tab's browser bench reads as when the tab's column mounted.
 */
export function EvalsTab({ project }: { project: string }): ReactNode {
  const queryClient = useQueryClient();
  useEffect(() => releaseFirstPaint(queryClient), [queryClient]);
  const [state, setState] = useEvalsUrlState();
  const [timeline] = useTimelineUrlState();
  const search = useSettledSearch(timeline.filters);
  const daemon = useQuery(legionDaemonQuery(project));
  const settings = useQuery(projectDeliverySettingsQuery(project));
  const legion = daemon.data !== null;
  // Off for no settings row (null) and for delivery off, which is also how a row with no deploy
  // source reads, since Dispatch saves delivery on only with one; on until the read answers.
  const delivery = settings.data === undefined || settings.data?.delivery === true;
  const everySourceMissing = !legion && !delivery;
  const { cards: cardsScope, scope } = useTabScopes(
    project,
    state,
    narrowingQuery(timeline.filters, search)
  );
  const days = useMemo(() => brushDays(state.brush), [state.brush]);
  // The same sections, each with the same kinds, while the sources stand: each section's views and
  // the header's are read from them (`useEvalsViews`), and build their queries again only for
  // new ones.
  const sections = useMemo(
    () => (everySourceMissing ? LOGGED_ALONE : sectionsOf(legion, delivery)),
    [delivery, everySourceMissing, legion]
  );
  const ci = sections.some((section) => section.id === "ci");
  useEffect(() => {
    if (!ci) releaseJobLists(queryClient);
  }, [ci, queryClient]);
  const kinds = useMemo(
    () => [...new Set(sections.flatMap((section) => section.kinds))],
    [sections]
  );
  const unserved = useUnservedViews(scope, kinds, legion);
  return (
    <SectionColumn className="flex flex-col gap-6">
      <MountedMark />
      <div className="flex flex-col gap-2">
        <LiveHeader daemon={legion} kinds={kinds} onChange={setState} scope={scope} state={state} />
        {everySourceMissing || settings.data === null ? (
          <MissingSources everySource={everySourceMissing} project={project} />
        ) : null}
      </div>
      <EvalPanelHost kinds={kinds} scope={scope}>
        <SectionDrawing onEverySectionDrawn={bootWorkMayRun} onFirstScreenDrawn={firstScreenDrawn}>
          {sections.map((section) =>
            section.id === "timeline" ? (
              <TimelineSection
                brush={state.brush}
                key={section.id}
                onBrush={(brush) => setState({ ...state, brush })}
                project={project}
                scope={scope}
                unserved={unserved}
              />
            ) : (
              <EvalsSection
                id={section.id}
                key={section.id}
                kinds={section.kinds}
                // The target cards are the page's first section wherever it draws them.
                leads={section.id === "cards"}
                scope={section.id === "cards" ? cardsScope : scope}
                select={section.select}
                title={section.title}
                unserved={unserved}
                untilHeld={everySourceMissing}
                windowOnly={section.windowOnly}
              >
                {drawSection(section.id, project, scope, delivery, days)}
              </EvalsSection>
            )
          )}
        </SectionDrawing>
      </EvalPanelHost>
    </SectionColumn>
  );
}

/**
 * Marks `dispatch:evals-tab` on the page's performance timeline in the commit in which the tab
 * first mounts (`useDrawnMark`): the tab's first child, so its layout effect runs before every
 * section's own in that commit, and the mark is the moment the tab's column entered the document,
 * ahead of the sections' marks. It renders nothing.
 */
function MountedMark(): null {
  useDrawnMark("dispatch:evals-tab", true);
  return null;
}
