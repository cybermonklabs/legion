# The image guard

An Oh My Pi built before the `session.storage` setting ignores the two variables and keeps sessions on files without a word
— the one silent fallback this setting must never allow.
The check is the image build's: `legion probe-image`, which the image build runs before it publishes, starts the image's own Oh My Pi with a nonsense `OMP_SESSION_STORAGE` value and passes only if it refuses, then prints `session-storage=probed` on its OK line.
The daemon's boot run of the command, in its probe Sandbox, does not make the check, and its OK line says `session-storage=skipped`.
The daemon's image probe passes only an OK line that carries its daemon API contract, and it reads neither state of the session-storage mark.
The daemon never probes a host Oh My Pi for this: pods run the image's build, not the host's.
