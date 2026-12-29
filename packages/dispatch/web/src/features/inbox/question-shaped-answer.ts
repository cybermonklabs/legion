import { ownWords } from "../threads/quote-reply";

const questionStart = /^(?:who|what|why|how|when|where|which|can|could|should|is|are|do|does)\b/iu;

export function isQuestionShapedAnswer(value: string): boolean {
  const answer = ownWords(value).trim();
  return answer.endsWith("?") || questionStart.test(answer);
}
