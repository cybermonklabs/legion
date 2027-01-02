package dispatchwire

// RecipientPreference is the Prefer value with which a client asks a write for its recipients. The
// server then adds the write_recipients member to an answer that is no JSON object too, in the
// form {"value": ANSWER, "write_recipients": ...}, and names this value in Preference-Applied.
const RecipientPreference = `return=representation; include="dispatch-recipients"`
