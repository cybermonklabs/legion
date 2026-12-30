import {
  type MouseEvent,
  type ReactNode,
  type RefObject,
  Suspense,
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { flushSync } from "react-dom";
import { useLocation, useNavigate } from "react-router-dom";

import { artifactAtAddress, primarySpec } from "../../../api/issue-cache";
import { afterComponents } from "../../../components/after-components";
import {
  abortOnReaderAct,
  focusForFollowing,
  useDelayedFocus,
} from "../../../components/reader-acts";
import { takeRoutePress } from "../../../lib/browser-timings";
import { pageMutedText } from "../../../theme/shell-classes";
import { ArtifactDocument } from "../../artifacts/ArtifactDocument";
import { buildIssuePath } from "../../refs/page-routes";
import { focusIsLoose, focusOnDocument, isPageMainFocus } from "../../shell/roving";
import { DocumentStages } from "../document-stage";
import { blurForKeptSlot } from "../focused-node";
import { bringOnScreen } from "../identity-block";
import { issueAddress } from "../issue-address";
import { pageChrome } from "../page-structure";
import { ANSWER_LINES, PRESET_NAMES, type Preset } from "../page-words";
import { useFollowingReaderActs } from "../reader-acts";
import type { SlotProps } from "../slot-props";
import { FAILED_READ_RETRY, TAB_STOP_ROW } from "../tree-focus";
import { BodySlot } from "./body";
import { FailedLineLeaves } from "./failed-read-line";
import { useFollowing } from "./following";
import { ViewDashboardSlot } from "./view-dashboard";
import { ViewDecisionsSlot } from "./view-decisions";
import { ViewPlanSlot } from "./view-plan";
import { useViewPress, useViewPresses, type ViewPress } from "./view-press";
import { ViewSpecSlot } from "./view-spec";
import { ViewThreadsSlot } from "./view-threads";
import { ViewVerificationSlot } from "./view-verification";

export function StageSlot({
  filled = SLOT_FILLED,
  views = VIEW_SLOTS,
  ...props
}: SlotProps & {
  readonly filled?: SlotsFilled;
  readonly views?: ViewSlots;
}): ReactNode {
  const { hash, pathname, search } = useLocation();
  const navigate = useNavigate();
  const following = useFollowing();
  const press = useViewPress(following);
  const address = issueAddress(props.route, search, hash, primarySpec(props.issue)?.slug);
  const saved =
    props.route.kind !== "artifact" ||
    address.version === undefined ||
    address.document === undefined
      ? undefined
      : artifactAtAddress(props.issue.artifacts, address.document);
  const preset = press?.preset ?? address.preset;
  const beside =
    press === undefined && address.target !== undefined && address.document === undefined;
  const told = useRef<string | undefined>(undefined);
  const [undrawn, setUndrawn] = useState<string>();
  const onAddressDrawn = useCallback(
    (drawn: boolean) => {
      if (!beside || told.current === following) return;
      told.current = following;
      if (drawn) return;
      setUndrawn(following);
    },
    [beside, following]
  );
  const acts = useFollowingReaderActs();
  const swapped = undrawn === following;
  const retryActs = useRef<AbortController | undefined>(undefined);
  const retryFollowing = useRef<string | undefined>(undefined);
  const watchRetry = useDelayedFocus();
  const retry = useCallback(() => {
    retryFollowing.current = following;
    retryActs.current = watchRetry(() => false);
  }, [following, watchRetry]);
  // biome-ignore lint/correctness/useExhaustiveDependencies: `following` is the trigger: a Retry's hand-off ends with the following it was armed in, and the release reads only refs
  useLayoutEffect(
    () => () => {
      retryActs.current?.abort();
      retryActs.current = undefined;
      retryFollowing.current = undefined;
    },
    [following]
  );
  const outline = beside && (!filled[preset] || swapped);
  const View = outline ? undefined : views[preset];
  const follow = useFollowPress(following, press, acts);
  const { mounting, mounts, waitsToMount } = useViewMount(preset, View === undefined, follow);
  useTakeViewPresses({
    following,
    here: `${pathname}${search}${hash}`,
    preset,
    views,
    waitsToMount,
  });
  return (
    <DocumentStages>
      {mounting ? (
        <p
          aria-busy="true"
          aria-label={PRESET_NAMES[preset]}
          className={`py-4 text-sm ${pageMutedText}`}
          data-view-loading={preset}
          role="status"
          {...pageChrome}
        >
          {PRESET_NAMES[preset]} · {ANSWER_LINES.loading_view}
        </p>
      ) : null}
      <KeptSlot kept={mounting} key={`mount-${mounts}`}>
        {mounting ? null : saved?.kind === "doc" ? (
          <StageBox>
            <ArtifactDocument
              artifact={saved}
              askId={address.documentItem?.kind === "ask" ? address.documentItem.id : undefined}
              commentId={
                address.documentItem?.kind === "comment" ? address.documentItem.id : undefined
              }
              isClosed={props.issue.closed_at !== null}
              onVersionChange={(version) =>
                void navigate(
                  buildIssuePath({
                    key: props.issue.key,
                    kind: "artifact",
                    slug: saved.slug,
                    ...(version === null ? {} : { version }),
                  })
                )
              }
              owner={{ key: props.issue.key, kind: "issue" }}
              showDiff={false}
              version={address.version}
            />
          </StageBox>
        ) : View === undefined ? (
          <StageBox>
            <BodySlot
              {...props}
              retryActs={swapped && retryFollowing.current === following ? retryActs : undefined}
            />
          </StageBox>
        ) : (
          <ViewStage acts={acts} key={preset} onRetry={retry}>
            <View {...props} acts={acts} onAddressDrawn={onAddressDrawn} />
          </ViewStage>
        )}
      </KeptSlot>
    </DocumentStages>
  );
}

function useViewMount(
  preset: Preset,
  drawsBody: boolean,
  follow: (preset: Preset) => void
): {
  mounting: boolean;
  mounts: number;
  waitsToMount: (drawsBody: boolean) => boolean;
} {
  const drewBody = useRef(false);
  const waitsToMount = useCallback((body: boolean) => !(drewBody.current && body), []);
  const [mount, setMount] = useState({ mounts: 0, preset, ready: true });
  if (mount.preset !== preset) {
    setMount({ mounts: mount.mounts, preset, ready: !waitsToMount(drawsBody) });
  }
  const mounting = mount.preset !== preset || !mount.ready;
  useLayoutEffect(() => {
    drewBody.current = !mounting && drawsBody;
  }, [drawsBody, mounting]);
  useEffect(() => {
    if (!mounting) return;
    return afterComponents(() => {
      follow(preset);
      flushSync(() =>
        setMount((last) =>
          last.preset === preset ? { mounts: last.mounts + 1, preset, ready: true } : last
        )
      );
    });
  }, [follow, mounting, preset]);
  return { mounting, mounts: mount.mounts, waitsToMount };
}

function useTakeViewPresses(drawn: {
  readonly following: string;
  readonly here: string;
  readonly preset: Preset;
  readonly views: ViewSlots;
  readonly waitsToMount: (drawsBody: boolean) => boolean;
}): void {
  const presses = useViewPresses();
  const last = useRef(drawn);
  useLayoutEffect(() => {
    last.current = drawn;
  });
  useLayoutEffect(() => {
    const take = (preset: Preset, to: string): boolean => {
      const { following, here, views, waitsToMount } = last.current;
      const held = presses.held();
      const live = held?.from === following ? held : undefined;
      if (live?.preset === preset) return true;
      if (
        live === undefined &&
        (preset === last.current.preset || !waitsToMount(views[preset] === undefined))
      ) {
        return false;
      }
      presses.set(
        to === here ? undefined : { from: following, handBack: takeRoutePress(), preset, to }
      );
      return true;
    };
    presses.take = take;
    return () => {
      if (presses.take === take) presses.take = undefined;
      presses.set(undefined);
    };
  }, [presses]);
}

function useFollowPress(
  following: string,
  press: ViewPress | undefined,
  acts: RefObject<AbortController | undefined>
): (preset: Preset) => void {
  const presses = useViewPresses();
  const navigate = useNavigate();
  const go = useRef(navigate);
  useLayoutEffect(() => {
    go.current = navigate;
  });
  useLayoutEffect(() => {
    const held = presses.held();
    if (held !== undefined && held.from !== following) presses.set(undefined);
  }, [following, presses]);
  const pressActs = useRef<AbortController | undefined>(undefined);
  const follow = useCallback(
    (preset: Preset) => {
      const held = presses.held();
      if (held?.preset !== preset) return;
      const acted = pressActs.current?.signal.aborted === true;
      held.handBack();
      flushSync(() => {
        presses.set(undefined);
        go.current(held.to);
      });
      if (acted) acts.current?.abort();
    },
    [acts, presses]
  );
  useLayoutEffect(() => {
    if (press === undefined) return;
    const { preset } = press;
    const watched = abortOnReaderAct(() => follow(preset));
    pressActs.current = watched;
    return () => watched.abort();
  }, [follow, press]);
  return follow;
}

export interface ViewSlotProps extends SlotProps {
  readonly acts?: RefObject<AbortController | undefined>;
  readonly onAddressDrawn: (drawn: boolean) => void;
}

export type ViewSlots = Readonly<Record<Preset, ((props: ViewSlotProps) => ReactNode) | undefined>>;

export const VIEW_SLOTS: ViewSlots = {
  conversation: undefined,
  dashboard: ViewDashboardSlot,
  decisions: ViewDecisionsSlot,
  plan: ViewPlanSlot,
  spec: ViewSpecSlot,
  threads: ViewThreadsSlot,
  verification: ViewVerificationSlot,
};

export type SlotsFilled = Readonly<Record<Preset, boolean>>;

export const SLOT_FILLED: SlotsFilled = {
  conversation: true,
  dashboard: true,
  decisions: true,
  plan: true,
  spec: true,
  threads: true,
  verification: true,
};

const SLOT_TREE = '[role="tree"]';

export function ViewStage({
  acts: followingActs,
  box: given,
  children,
  onRetry,
}: {
  acts?: RefObject<AbortController | undefined>;
  box?: RefObject<HTMLDivElement | null>;
  children: ReactNode;
  onRetry?: () => void;
}): ReactNode {
  const own = useRef<HTMLDivElement>(null);
  const box = given ?? own;
  const watchFocus = useDelayedFocus();
  useEffect(() => {
    const stage = box.current;
    if (stage === null) return;
    let bring = false;
    let placed: Element | null = null;
    const ending = new Set<number>();
    let acts: AbortController;
    let following: AbortSignal | undefined;
    const place = (to: HTMLElement): void => {
      const signal = acts.signal;
      if (signal.aborted) return;
      focusForFollowing(following ?? signal, to, { preventScroll: true });
      if (bring) {
        requestAnimationFrame(() => {
          if (!signal.aborted && document.activeElement === to) bringOnScreen(to);
        });
      }
    };
    const take = (): boolean => {
      const signal = acts.signal;
      if (signal.aborted) return true;
      const active = document.activeElement;
      const onTree = active?.matches(SLOT_TREE) === true && stage.contains(active);
      if (!focusIsLoose(stage) && !onTree) return true;
      const to =
        stage.querySelector<HTMLElement>(TAB_STOP_ROW) ??
        stage.querySelector<HTMLElement>(FAILED_READ_RETRY);
      if (to === null) return false;
      place(to);
      placed = to;
      const frame = requestAnimationFrame(() => {
        ending.delete(frame);
        placed = null;
        if (!signal.aborted && focusIsLoose(stage)) place(to);
      });
      ending.add(frame);
      return true;
    };
    const drawn = new MutationObserver(() => {
      if (take()) drawn.disconnect();
    });
    const watch = (original?: AbortSignal) => {
      drawn.disconnect();
      following = original;
      acts = watchFocus(isPageMainFocus, original);
      acts.signal.addEventListener("abort", () => drawn.disconnect(), { once: true });
      if (!take()) drawn.observe(stage, { childList: true, subtree: true });
    };
    watch(followingActs?.current?.signal);
    const treeFocused = (event: FocusEvent) => {
      const target = event.target;
      if (!(target instanceof Element) || !target.matches(SLOT_TREE)) return;
      const from = event.relatedTarget;
      if (from instanceof Node && from !== placed && stage.contains(from)) return;
      if (stage.querySelector(TAB_STOP_ROW) !== null) return;
      bring = true;
      watch();
    };
    stage.addEventListener("focusin", treeFocused);
    return () => {
      drawn.disconnect();
      acts.abort();
      stage.removeEventListener("focusin", treeFocused);
      for (const frame of ending) cancelAnimationFrame(frame);
    };
  }, [box, followingActs, watchFocus]);
  return (
    <StageBox box={box} onRetry={onRetry}>
      {children}
    </StageBox>
  );
}

function StageBox({
  box: given,
  children,
  onRetry,
}: {
  box?: RefObject<HTMLDivElement | null>;
  children: ReactNode;
  onRetry?: () => void;
}): ReactNode {
  const own = useRef<HTMLDivElement>(null);
  const box = given ?? own;
  const retryPressed = useCallback(
    (event: MouseEvent<HTMLDivElement>) => {
      const control =
        event.target instanceof Element ? event.target.closest(FAILED_READ_RETRY) : null;
      if (
        control !== null &&
        control.getAttribute("aria-busy") !== "true" &&
        (control.contains(document.activeElement) || focusIsLoose(control))
      ) {
        onRetry?.();
      }
    },
    [onRetry]
  );
  const lineLeaves = useCallback(() => {
    queueMicrotask(() => {
      const stage = box.current;
      if (stage === null || !focusOnDocument()) return;
      const to =
        stage.querySelector<HTMLElement>(FAILED_READ_RETRY) ??
        stage.querySelector<HTMLElement>(TAB_STOP_ROW) ??
        stage.querySelector<HTMLElement>(SLOT_TREE);
      to?.focus({ preventScroll: true });
    });
  }, [box]);
  return (
    <FailedLineLeaves.Provider value={lineLeaves}>
      <div
        className="contents"
        onClickCapture={onRetry === undefined ? undefined : retryPressed}
        ref={box}
      >
        {children}
      </div>
    </FailedLineLeaves.Provider>
  );
}

function KeptSlot({ children, kept }: { children: ReactNode; kept: boolean }): ReactNode {
  const box = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const focused = document.activeElement;
    if (kept && focused instanceof HTMLElement && box.current?.contains(focused) === true) {
      blurForKeptSlot(focused);
    }
  }, [kept]);
  return (
    <div className="contents" hidden={kept} ref={box}>
      <Suspense fallback={null}>
        <HeldWhileKept kept={kept}>{children}</HeldWhileKept>
      </Suspense>
    </div>
  );
}

function HeldWhileKept({ children, kept }: { children: ReactNode; kept: boolean }): ReactNode {
  const [never] = useState(neverSettling);
  if (kept) throw never;
  return children;
}

function neverSettling(): Promise<never> {
  return new Promise<never>(() => {});
}
