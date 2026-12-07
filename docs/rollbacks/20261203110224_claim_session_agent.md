## Rolling back the release that records the agent of a claim's session

Before a rollback past `20261203110224_claim_session_agent`, let each issue whose plan a later version changed reach its next step's start, or stop it.
A later version of a plan can give the name a stopped task's agent ran under to a new agent, and the migration's way back, the last paragraph of its header, drops the record of which of the two a claim's session is (`claims.session_agent`).
The earlier release resumes the session a claim holds for whichever step's agent it starts next, so a claim whose session was another agent's at the rollback, a step of a new agent that had not started yet, is resumed for the new agent once.
