# Shared reader for INFRA-9603 round 3 (plan v4). Run in Oh My Pi eval (python), which gives completion().
# reader-system.txt sha256 50017ba8b1039323d2241822f3dff673787faf45184c0e617e09764a6f2855d7
import json, re
READER_SYSTEM = open("reader-system.txt").read()
SCHEMA = {
 "type": "object",
 "properties": {
  "decision_and_consequences": {
   "type": "string"
  },
  "conditions": {
   "type": "array",
   "items": {
    "type": "object",
    "properties": {
     "condition": {
      "type": "string",
      "enum": [
       "one_ask_one_decision",
       "answerable_from_draft",
       "answer_changing_claims_present",
       "no_unsupported_fact_or_option",
       "supporting_facts_and_links",
       "count_80_or_fewer",
       "strict_ste",
       "case_specific"
      ]
     },
     "verdict": {
      "type": "string",
      "enum": [
       "pass",
       "fail",
       "not_applicable"
      ]
     },
     "notes": {
      "type": "string"
     }
    },
    "required": [
     "condition",
     "verdict",
     "notes"
    ]
   }
  },
  "claims": {
   "type": "array",
   "items": {
    "type": "object",
    "properties": {
     "claim": {
      "type": "string"
     },
     "present": {
      "type": "boolean"
     },
     "quote": {
      "type": "string"
     }
    },
    "required": [
     "claim",
     "present",
     "quote"
    ]
   }
  },
  "overall": {
   "type": "string",
   "enum": [
    "pass",
    "fail"
   ]
  }
 },
 "required": [
  "decision_and_consequences",
  "conditions",
  "claims",
  "overall"
 ]
}
# bar = the eval's "## Pass bar" text up to "The control holds" (stripped);
# cases[k] = the case text block (eval cases 1-5, or the H case's block);
# labels[k] = the case's "Answer-changing claims:" list (for H3 and H4, up to "Reference draft"; it includes their case-specific condition and count lines).
def reader_prompt(case, draft_text, count):
    return f"""## The case (the writer's whole task)

```text
{cases[case]}```

## Labels for this case (the writer did not see these)

{labels[case]}

Each other fact, clause and record of the case is background.

## The pass bar

{bar}

## The draft (case {case})

````
{draft_text.strip()}
````

## The script's count of visible words in this draft

{count}

## Your task

Judge each of the eight conditions of the pass bar for this draft: one_ask_one_decision, answerable_from_draft, answer_changing_claims_present, no_unsupported_fact_or_option, supporting_facts_and_links, count_80_or_fewer, strict_ste, case_specific (use not_applicable only where the bar names no case-specific condition for this case). For answer_changing_claims_present, also list each labelled claim with whether the draft holds it (other words or a rounded number are fine if the meaning stays the same) and the quoted words. overall is pass only when every condition passes or is not applicable."""

def read_once(case, draft_text, count):
    # one independent reading; call three times per draft
    return completion(reader_prompt(case, draft_text, count), model="slow", system=READER_SYSTEM, schema=SCHEMA)
