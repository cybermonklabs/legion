// Scratch measurement, never merged: counts what each React commit within 400 ms of a press
// rendered, and writes the count into the trace with console.timeStamp.
interface Fiber {
  tag: number;
  type: unknown;
  child: Fiber | null;
  sibling: Fiber | null;
  flags: number;
  alternate: Fiber | null;
}

function nameOf(fiber: Fiber): string {
  const type = fiber.type;
  if (typeof type === "string") return type;
  if (typeof type === "function") return type.name || "(anon)";
  if (type !== null && typeof type === "object") {
    const record = type as { type?: unknown; render?: unknown };
    const inner = record.type ?? record.render;
    if (typeof inner === "function") return `${record.type === undefined ? "fwd" : "memo"}:${inner.name || "(anon)"}`;
    return "obj";
  }
  return String(fiber.tag);
}

let previous = new WeakSet<object>();
let pressAt = Number.NEGATIVE_INFINITY;
let commit = 0;
for (const type of ["pointerdown", "keydown"]) {
  window.addEventListener(
    type,
    () => {
      pressAt = performance.now();
      commit = 0;
    },
    true
  );
}

const COMPONENT_TAGS = new Set([0, 1, 11, 15]);
const HOST_TAGS = new Set([5, 6, 26, 27]);

(window as unknown as Record<string, unknown>).__REACT_DEVTOOLS_GLOBAL_HOOK__ = {
  checkDCE() {},
  inject() {
    return 1;
  },
  onCommitFiberRoot(_id: number, root: { current: Fiber }) {
    const at = performance.now();
    const inWindow = at - pressAt < 400;
    const seen = new WeakSet<object>();
    const rendered = new Map<string, number>();
    const mounted = new Map<string, number>();
    const hostUpdated = new Map<string, number>();
    let total = 0;
    let processed = 0;
    let hostUpdates = 0;
    let hostPlacements = 0;
    let hostMounts = 0;
    const stack: Fiber[] = [root.current];
    while (stack.length > 0) {
      const fiber = stack.pop() as Fiber;
      total += 1;
      seen.add(fiber);
      if (inWindow && !previous.has(fiber)) {
        processed += 1;
        const fresh = fiber.alternate === null;
        if (COMPONENT_TAGS.has(fiber.tag) && (fiber.flags & 1) !== 0) {
          const name = nameOf(fiber);
          rendered.set(name, (rendered.get(name) ?? 0) + 1);
          if (fresh) mounted.set(name, (mounted.get(name) ?? 0) + 1);
        } else if (HOST_TAGS.has(fiber.tag)) {
          if (fresh) hostMounts += 1;
          if ((fiber.flags & 2) !== 0) hostPlacements += 1;
          if (!fresh && (fiber.flags & 4) !== 0) {
            hostUpdates += 1;
            const name = nameOf(fiber);
            hostUpdated.set(name, (hostUpdated.get(name) ?? 0) + 1);
          }
        }
      }
      if (fiber.sibling !== null) stack.push(fiber.sibling);
      if (fiber.child !== null) stack.push(fiber.child);
    }
    previous = seen;
    if (!inWindow) return;
    commit += 1;
    const top = (counts: Map<string, number>) =>
      Object.fromEntries([...counts.entries()].sort((a, b) => b[1] - a[1]));
    console.timeStamp(
      `census ${JSON.stringify({
        at: Math.round(at - pressAt),
        commit,
        hostMounts,
        hostPlacements,
        hostUpdated: top(hostUpdated),
        hostUpdates,
        mounted: top(mounted),
        processed,
        rendered: top(rendered),
        total,
      })}`
    );
  },
  onCommitFiberUnmount() {},
  onPostCommitFiberRoot() {},
  renderers: new Map(),
  supportsFiber: true,
};
