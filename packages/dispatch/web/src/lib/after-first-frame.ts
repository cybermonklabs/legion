/** Runs `run` once the frame after this one has been drawn: in an animation frame's callback,
 *  which a browser runs before that frame's layout and its observers' notices, a task that runs
 *  after them. The function it returns cancels it. What waits for a `ResizeObserver`'s first
 *  notice reads the page here where none has come (`SectionColumn`, `useFootInset`). */
export function afterFirstFrame(run: () => void): () => void {
  let timer: ReturnType<typeof setTimeout> | undefined;
  if (typeof requestAnimationFrame !== "function") {
    timer = setTimeout(run, 0);
    return () => clearTimeout(timer);
  }
  const frame = requestAnimationFrame(() => {
    timer = setTimeout(run, 0);
  });
  return () => {
    cancelAnimationFrame(frame);
    clearTimeout(timer);
  };
}
