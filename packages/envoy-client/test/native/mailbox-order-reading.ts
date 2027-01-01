export class MailboxReading {
  number?: bigint;
  reach = 0n;
  reached = 0n;
  #store = "";
  #before = "";
  readonly #tops = new Map<string, bigint>();

  get top(): bigint {
    return this.#tops.get(this.#store) ?? 0n;
  }

  follows(store: string | undefined): void {
    this.#store = store ?? "";
    this.number = undefined;
    this.reach = 0n;
    this.reached = 0n;
  }

  names(): void {
    this.#before = this.#store;
  }

  tells(store: string, seq: bigint): void {
    this.#raises(store, seq);
    if (store === this.#store && seq > this.reached) this.owes(seq);
  }

  tellsPage(store: string, copies: readonly { readonly seq: bigint }[], through: bigint): void {
    for (const { seq } of copies) this.tells(store, seq);
    this.tells(store, through);
  }

  hearsLive(store: string, seq: bigint): boolean {
    if (store === this.#before) this.tells(store, seq);
    else if (this.#before === "") this.#raises(store, seq);
    return store === this.#before;
  }

  owes(seq: bigint): void {
    if (seq > this.reach) this.reach = seq;
  }

  moves(seq: bigint): void {
    this.tells(this.#store, seq);
    if (this.number === undefined || seq > this.number) this.number = seq;
    if (this.number > this.reached) this.reached = this.number;
    if (this.reach <= this.number) this.reach = 0n;
  }

  #raises(store: string, seq: bigint): void {
    if (seq > (this.#tops.get(store) ?? 0n)) this.#tops.set(store, seq);
  }
}
