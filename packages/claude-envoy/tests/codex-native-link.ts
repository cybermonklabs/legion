import { messageFor } from "@legion/envoy-client/errors"
import type { HostWord } from "@legion/envoy-client/host/session-transport"
import type { GivenItem } from "@legion/envoy-client/test/stand-in-library"
import type { NativeAnswer, NativeCall, NativeCalls, NativeSeen } from "./codex-native-build"

type Result<Name extends keyof NativeCalls> = Awaited<ReturnType<NativeCalls[Name]>>

export interface SentFrame {
  word(): HostWord | undefined
  isHandled(): boolean
  isGivenBack(): boolean
}

export class NativeLink {
  isReady = false
  #send: ((call: NativeCall) => void) | undefined
  #calls = 0
  readonly #open = new Map<number, PromiseWithResolvers<unknown>>()

  opened(send: (call: NativeCall) => void): void {
    this.isReady = false
    this.#send = send
  }

  closed(): void {
    this.isReady = false
  }

  readonly answered = ({ id, value, error }: NativeAnswer): void => {
    if (id === 0) this.isReady = true
    const call = this.#open.get(id)
    this.#open.delete(id)
    if (error === undefined) call?.resolve(value)
    else call?.reject(new Error(error))
  }

  call<Name extends keyof NativeCalls>(
    name: Name,
    ...args: Parameters<NativeCalls[Name]>
  ): Promise<Result<Name>> {
    if (!this.isReady || this.#send === undefined) throw new Error("no native test server runs")
    this.#calls += 1
    const answer = Promise.withResolvers<unknown>()
    this.#open.set(this.#calls, answer)
    this.#send({ id: this.#calls, name, args })
    return answer.promise as Promise<Result<Name>>
  }

  look(): Promise<NativeSeen> {
    return this.call("look")
  }

  give(
    session: string,
    payload: string,
    item: GivenItem = {},
    told: (text: string) => void = () => undefined,
  ): SentFrame {
    const { event_id: id }: { readonly event_id: string } = JSON.parse(payload)
    let word: HostWord | undefined
    void this.call("give", session, id, payload, item).then(
      (answer) => {
        word = answer
        told(`${id}: ${JSON.stringify(answer)}`)
      },
      (error: unknown) => {
        word = "not-now"
        told(`${id}: ${messageFor(error)}`)
      },
    )
    return {
      word: () => word,
      isHandled: () => word === "handled" || word === "handled-before",
      isGivenBack: () => word === "not-now",
    }
  }

  async hasOpened(session: string): Promise<boolean> {
    if (!this.isReady) return false
    const { libraries } = await this.look()
    return libraries.some((library) => library.session === session && !library.isClosed)
  }
}
