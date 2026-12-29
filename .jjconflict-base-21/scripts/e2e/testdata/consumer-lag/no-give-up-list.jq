# A day whose samples carry no give-up list: the state left intakeGiveUps.consumers off, as it does
# for a reader below contract 228, and the sampler wrote null.
include "samples"; day | map(.intakeGiveUps = null)
