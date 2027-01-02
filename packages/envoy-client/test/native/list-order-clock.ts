const PAUSES = [10_000, 20_000];

export class ListClock {
  now = 0;
  #pauses: readonly number[] = PAUSES;
  #next = 0;

  get canSend(): boolean {
    return this.now >= this.#next;
  }
  get waitsFor(): number {
    return Math.max(0, this.#next - this.now);
  }
  advances(ms: number): boolean {
    this.now += ms;
    return true;
  }
  sent(): void {
    const [pause = 30_000, ...later] = this.#pauses;
    this.#next = this.now + pause;
    this.#pauses = later;
  }
  answered(): void {
    this.#pauses = PAUSES;
    this.#next = this.now;
  }
  reconnects(): void {
    this.#pauses = PAUSES;
    this.#next = this.now;
  }
}
