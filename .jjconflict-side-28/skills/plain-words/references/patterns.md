# Pattern catalog

Keep rule numbers stable.
Leave a gap when a rule is removed.
Use the tests in `SKILL.md` to decide whether to flag a passage, and this catalog to identify the pattern and its fix.

**False-positive floor.** One instance of a pattern does not fail the density test.
Use the threshold in `SKILL.md` test 5.
Exclude these from findings:

- Text inside quotation marks, the title of a cited work, and code.
- A term the domain uses for one exact meaning.
- Deliberate repetition for emphasis, or one short sentence for emphasis.
- A scope statement, safety notice, or real correction.
- A letter's greeting, heading, or sign-off.
  The sign-off is the closing word and name, not a stock line before them.

## Content

1. **Puffery.** A claim of importance stapled to an ordinary fact: "marks a turning point", "plays a vital role", "a testament to", "in today's landscape". Delete the claim and keep the fact.
2. **Trailing -ing analysis.** A clause bolted on the end that explains significance: "highlighting", "ensuring", "reflecting", "showcasing", "underscoring". Delete the clause; the sentence survives.
3. **Promotional adjectives.** "Vibrant", "seamless", "robust", "groundbreaking", "stunning", "thoughtfully designed", "powerful yet simple". State the property or delete the claim.
4. **Vague attribution.** "Experts believe", "industry reports suggest", "widely regarded", "studies show". Name the source or cut the claim. Never invent a source.
5. **Formulaic outlook.** "Despite challenges, continues to thrive"; a closing paragraph about the bright future. State any real limitation or plan in plain words. End on the last concrete fact.
6. **Setup-reversal copy.** "Ten features. Zero headaches." "Everything changed. Your invoice didn't." State the facts directly. Cut the sentence if it has no facts.
7. **Faux insight.** "The part everyone misses", "what nobody tells you", "the real question is", "at its core". Cut the setup and let the claim stand.
8. **Commentary on the writing.** "This matters more than it sounds", "the key point is", "as you can see", "in other words" when nothing was unclear. Delete the aside. If the point is unclear, give the support the source provides.
9. **Rejecting an alternative no one raised.** "A tempting approach would be", "some might say", "this isn't about X". Remove the fake option and state the real constraint.

## Language

10. **Model vocabulary.** Delve, tapestry, testament, underscore, showcase, garner, interplay, intricate, enduring, foster, crucial, pivotal, additionally, moreover, enhance, leverage, utilize, facilitate, landscape and realm and journey as abstractions. Use the plain word for the actual claim.
11. **Long ways to say "is" or "has".** "Acts as", "functions as", "serves as", "offers", "boasts", "represents" where the sentence means "is" or "has". Use the short verb.
12. **Not X but Y.** "It's not just a linter, it's a system." "The question isn't A, it's B." Nobody claimed X; state Y.
13. **Forced triads.** Three adjectives, three examples, three beats added for rhythm. Keep the items that are true and specific.
14. **Synonym cycling.** The same thing called three names in one passage. Pick one term and repeat it; in technical writing, repetition is precision.
15. **A span that is really a list.** "From onboarding to billing" when onboarding and billing are two items, not the ends of anything. Name the items.
16. **Filler.** "In order to" is "to". "Due to the fact that" is "because". "It is important to note that" is nothing. "At this point in time" is "now".
17. **Stacked hedges.** "Could potentially possibly" is "may". One hedge, and only when the uncertainty is real.
18. **Adverbs doing a verb's work.** "Runs quickly" becomes "finishes in 40 ms"; "significantly improves" becomes the measured change. When the adverb carries the meaning, replace the verb or supply the number.
19. **Verbs turned into nouns.** "The demotion of the grid is the change" is "demote the grid". Prefer the verb.
20. **Borrowed metaphors for ordinary operations.** Words from physics, strategy, or machinery standing in for a plain code action: a "vector" that is a method, a "surface" that is an API, a "primitive" that is a function, a "lever" or "wedge" that is a change, a "north star" that is a goal, a "flywheel" that is a feedback loop, "evacuating" code that is being moved, a "substrate" that is a base layer, "gold-plating" that is more than the job needs, a "ratchet" that is a limit that only tightens, an "endgame" that is the last phase. Name the operation or the thing.
21. **Feeling instead of mechanism.** "Deploys feel effortless", "errors are handled gracefully", "the API gets out of your way". Name what the reader can do or check: "a failed deploy rolls back within one minute", "a malformed row is skipped and logged with its line number".

## Structure

22. **Dense sentences.** A sentence the reader parses twice. One idea per sentence; a chain of semicolons becomes a list.
23. **Passive hiding the actor.** "Queries are validated" leaves the reader guessing who validates; "the compiler validates queries" does not. Keep the passive when the actor is unknown or naming it adds nothing.
24. **Buried decision.** The conclusion arrives after its rationale. Conclusion, then reason, then background.
25. **Heading restated in the first sentence.** Delete the restatement; start with the content.
26. **Summary-recap ending.** "In conclusion", "overall", a paragraph that repeats the piece. End on the last concrete point or the next action.
27. **Dramatic fragments.** "No priors. No nostalgia. The old rules were gone." One short sentence can land a point; a row of them is a pose. Rewrite as sentences.
28. **Colon reveal.** "The detail that makes it work: a separate grader." A colon can introduce a list or quote. Do not use it to create suspense or join separate sentences.

## Formatting

Read `skill://plain-words/references/presentation.md#formatting` for rules 29–35: punctuation, emphasis, headings, emoji, layout and quotes.

## Chat artifacts

Read `skill://plain-words/references/presentation.md#chat-artifacts` for rules 36–41: stock phrases, praise, point announcements, report narration, knowledge gaps and check counts.

## Plain speech

42. **Clipped sentences.** Dropped articles, missing verbs, symbols in place of words, or abbreviations that make the reader decode the line: "Retry fails → page on-call, no rollback." Write the sentence: "A failed retry pages the on-call engineer and does not roll back." This rewrite assumes an automatic page and an engineer on call. Expand only from what the source states. When a full sentence would need a guess, keep the source's words. A guess can be the actor, the tense, a cause, how certain the claim is, or what an abbreviation stands for. A clipped line the reader gets on the first pass stays, and so do fragments the format expects, such as table cells, commit subjects, and changelog lines.
43. **Figurative phrasing.** A figure where a literal phrase exists: an aphorism ("ship it or kill it"), code given intent, knowledge, or judgment it does not have ("the config knows about the queue"), a verb borrowed from physical action ("the flag rides along", "retries sit on top of the queue"). Say what happens: "the config lists the queue". Verbs for a literal operation, such as reads, rejects, and validates, stay. Rule 20 covers the nouns.
44. **Intensifiers.** "Critically", "genuinely", "actually", "simply", "deliberately", "explicitly" where the sentence says the same without them. Delete the word. Keep it when it changes the claim, as in "explicitly set" against a default or "deliberately skipped" against an accident.
