import { describe, expect, test } from "bun:test";
import vectors from "../fixtures/envoy-native/role-pass.json";
import { decodeRoleClaimAnswer, decodeRoleEndAnswer } from "./envoy-native-role-calls";
import {
  decodeRolePassMail,
  decodeRolePassRead,
  encodeRolePassMail,
  encodeRolePassRead,
  parseRoleGroupNumber,
  ROLE_GROUP_NUMBER_HEADER,
  ROLE_MOVE_HEADER,
  ROLE_PASS_MAIL_SUBJECT,
  ROLE_SIDE_CHANGED_HEADER,
  type RolePassRead,
  roleGroupNumberText,
} from "./envoy-native-role-pass";
import { decodeRoleSendAnswer } from "./envoy-native-role-service";
import { decodeRoleLeaseRead } from "./envoy-native-roles";

type Row = Record<string, unknown>;

interface Refusal {
  readonly name: string;
  readonly set?: Readonly<Row>;
  readonly unset?: readonly string[];
  readonly refusal: string;
}

const questions = vectors.questions as readonly {
  readonly name: string;
  readonly lenient?: boolean;
  readonly body: Row;
}[];
const first = questions[0]?.body as Row;

function changed({ set = {}, unset = [] }: Refusal, from: Row = first): string {
  const record = structuredClone(from);
  const parent = (path: string): [Row, string] => {
    const tokens = path.split(".");
    const key = tokens.pop() as string;
    return [tokens.reduce((at, token) => at[token] as Row, record), key];
  };
  for (const [path, value] of Object.entries(set)) {
    const [at, key] = parent(path);
    at[key] = value;
  }
  for (const path of unset) {
    const [at, key] = parent(path);
    expect(at).toHaveProperty(key);
    delete at[key];
  }
  return JSON.stringify(record);
}

describe("the question who holds a role, from the role service to a listener", () => {
  for (const { name, lenient, body } of questions) {
    test(`is taken and written again: ${name}`, () => {
      const text = JSON.stringify(body);
      const question = decodeRolePassRead(text);
      expect(decodeRolePassRead(new TextEncoder().encode(text))).toEqual(question);
      const { protocol, ...held } = lenient ? first : body;
      expect(protocol).toBe(1);
      expect(question).toEqual(held as unknown as RolePassRead);
      expect(JSON.parse(encodeRolePassRead(question))).toEqual(lenient ? first : body);
    });
  }

  for (const row of vectors.refused as readonly Refusal[]) {
    test(`is refused for its reason: ${row.name}`, () => {
      expect(() => decodeRolePassRead(changed(row))).toThrow(row.refusal);
    });
  }

  test("is not written for what its decoder refuses", () => {
    const question = decodeRolePassRead(JSON.stringify(first));
    expect(() => encodeRolePassRead({ ...question, role: "a.b" })).toThrow("names no role mailbox");
  });
});

describe("the word that mail waits, from the role service to the listeners", () => {
  test("has its own subject", () => {
    expect(ROLE_PASS_MAIL_SUBJECT).toBe(vectors.mail_subject as typeof ROLE_PASS_MAIL_SUBJECT);
  });

  for (const row of vectors.mail) {
    test(`is taken and written again: ${row.name}`, () => {
      const mail = decodeRolePassMail(row.text);
      expect(mail).toEqual({ ...row.mail, holder_epoch: BigInt(row.mail.holder_epoch) });
      if (!row.lenient) expect(encodeRolePassMail(mail)).toBe(row.text);
    });
  }

  for (const row of vectors.mail_refused as readonly Refusal[]) {
    test(`is refused for its reason: ${row.name}`, () => {
      const body = JSON.parse(vectors.mail[0]?.text ?? "") as Row;
      expect(() => decodeRolePassMail(changed(row, body))).toThrow(row.refusal);
    });
  }
});

describe("the number of a group's record on a call that is passed on", () => {
  for (const row of vectors.group_numbers as readonly { text: string; number?: number }[]) {
    test(`${JSON.stringify(row.text)} names ${row.number ?? "none"}`, () => {
      expect(parseRoleGroupNumber(row.text)).toBe(row.number);
      if (row.number !== undefined) expect(roleGroupNumberText(row.number)).toBe(row.text);
    });
  }

  test("is not written for a number that no record has", () => {
    for (const number of [-1, 0.5, 2 ** 53, Number.NaN]) {
      expect(() => roleGroupNumberText(number)).toThrow();
    }
  });
});

describe("the headers that carry the number of a group's record", () => {
  test("have one name in both languages", () => {
    expect(ROLE_GROUP_NUMBER_HEADER).toBe(vectors.group_number_header);
    expect(ROLE_SIDE_CHANGED_HEADER).toBe(vectors.side_changed_header);
    expect(ROLE_MOVE_HEADER).toBe(vectors.move_header);
  });

  const readers: Readonly<Record<string, (body: string) => unknown>> = {
    send: (body) => decodeRoleSendAnswer(body).outcome,
    read: (body) => decodeRoleLeaseRead(body)?.result,
    claim: (body) => decodeRoleClaimAnswer(body).result,
    release: (body) => decodeRoleEndAnswer(body).result,
  };
  for (const { call, body } of vectors.side_changed_answers) {
    test(`a ${call} is to be tried again where the side has changed`, () => {
      expect(readers[call]?.(JSON.stringify(body))).toBe("unavailable");
    });
  }
});
