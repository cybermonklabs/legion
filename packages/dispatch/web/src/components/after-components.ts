export const FRAME_WAIT_MS = 100;

export function afterComponents(then: () => void): () => void {
  let task: number | undefined;
  let cancelled = false;
  const go = () => {
    if (task !== undefined || cancelled) return;
    window.cancelAnimationFrame(frame);
    window.clearTimeout(late);
    task = window.setTimeout(() => {
      if (!cancelled) then();
    }, 0);
  };
  const frame = window.requestAnimationFrame(go);
  const late = window.setTimeout(go, FRAME_WAIT_MS);
  return () => {
    cancelled = true;
    window.cancelAnimationFrame(frame);
    window.clearTimeout(late);
    window.clearTimeout(task);
  };
}
