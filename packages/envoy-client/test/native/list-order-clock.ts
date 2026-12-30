/** The caller's retry clock. The module's service-named topic waits use the same milliseconds. */
export class ListClock {
  now = 0;
  #tries = 0;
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
    this.#next = this.now + [5_000, 10_000, 20_000, 30_000][Math.min(this.#tries, 3)]!;
    this.#tries += 1;
  }
  answered(): void {
    this.#tries = 0;
    this.#next = this.now;
  }
  reconnects(): void {
    this.#next = this.now;
  }
}
