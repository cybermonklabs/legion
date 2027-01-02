feat(envoy-client): the command reads events and searches at /api/v2 at a past time too (INFRA-10462)

The client asks one address for an issue's events, a document's events and a search, with as_of or without it, so the command calls no /api/v1 address for them.
A server older than as_of on a route refuses the read, and the refusal says so in words.

Omp-Session: 01a2c9fb-b466-73d9-a41e-8035ff8c9369
Legion-Role: implementer
