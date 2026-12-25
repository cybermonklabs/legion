3. Match board order exactly to plan line order for this project's keys (`daemon.project` prefix). Use the plan alone for order.
   An issue with no own priority takes the nearest priority above it.
   Make an issue P0 only on the project owner's own words cited on the issue, not from a plan line alone.
   P0 work starts outside the regular admission cap.
   Use your own broker credential for every write that makes work P0:
   - Set priority 0.
   - Move an issue under a P0 issue (`--parent`).
   - Clear an issue's priority to inherit P0 (`--clear-priority`).
   - File a child under a P0 issue with no priority of its own.

   On `403 OAUTH_SCOPE_REQUIRED`, tell the owner to set P0 in the browser.
   Give a new issue under a P0 issue a priority from 1 to 3 unless the owner's words make it P0.
   Set any other priority a line states, and leave it where it states none.
   Change the P0 bound (`set_p0_bound`, `clear_p0_bound`) only on a person's word, cited in its reason.

