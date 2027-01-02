export const LOOP_SLICE_MS = 50;

export class LoopSlice {
  #start = performance.now();

  get spent(): boolean {
    return performance.now() - this.#start >= LOOP_SLICE_MS;
  }

  async next(): Promise<void> {
    await new Promise<void>((resolve) => setTimeout(resolve, 0));
    this.#start = performance.now();
  }
}
