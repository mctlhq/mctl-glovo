# Design: remote Glovo sign-in from any device

Status: proposal for owner review, 2026-11-29. Nothing here is implemented and
nothing here is a GO. It reopens decision D4 of
[self-service-onboarding.md](self-service-onboarding.md). It supersedes the
approach of the draft prototype in pull request #4 for the hosted service.

Remote sign-in means: a person links a Glovo account from a web page, also on a
phone, and the Glovo sign-in runs in a browser that MCTL operates. The person's
password or sign-in code therefore passes through MCTL systems. With the
`glovo-link` helper it never does. That difference drives most of this document.

## 0. Decisions only the owner can take

| # | Decision | Recommendation |
|---|---|---|
| O1 | May a user's Glovo password and sign-in codes pass through MCTL's server? | Yes for the owner's own account in the experiments of section 11. For any other person: not before O2 is answered and that person has given the consent of section 9. If the answer is no, stop here and keep the helper only. |
| O2 | Legal and terms-of-service exposure (R1, R4 in [real-glovo-accounts.md](real-glovo-accounts.md)). The written legal read is parked for a cohort of up to about 20. Remote sign-in changes the facts it was parked on: MCTL would handle passwords of a service that has not agreed to this use, on a page that shows that service's sign-in form. | Get the written read before the first person other than the owner types a password into the product. Do not rely on the earlier parking decision. |
| O3 | Reopen D4: add remote sign-in as a second linking path? | Yes as a second path, after the gates in section 11. The helper stays and stays the recommended path for anyone with a computer. |
| O4 | Egress: send the sign-in browser through the same network address as all existing links? | Yes, through a separate proxy listener with its own allowlist, concurrency 1, tight caps and an automatic stop (section 7). Accept in writing that a block by Glovo would take down every link. |
| O5 | Consent: bump the single consent version, or record a separate opt-in consent for remote sign-in? | A separate opt-in consent. A version bump refuses every existing user until they consent again (section 9). |
| O6 | Anti-abuse and device-risk scripts on the Glovo page: block or allow? | Identify each host first. Do not block one in order to avoid being recognised. Allow it only by a reviewed change once it is identified. |
| O7 | Who may use it, if it ships? | Only principals with approved access, one sign-in at a time, within the existing capacity. |
| O8 | May a second person's account be used in experiments E1 and E4, before O2 is answered? | Yes, as the single exception to O1: experiments only, on the owner's computer, nothing stored, the person types their own credentials after giving written consent to a text that says where the browser runs and who can read the input. |

## 1. What is verified and what is assumed

Verified:

- One sign-in on the real Glovo web page succeeded in a headless Chromium
  (user agent `HeadlessChrome` 156 on Linux) running in a local container that
  left through the same network address as the hosted egress. Run by the owner
  on 2026-11-29. The report showed: outcome captured; access token, refresh
  token, device id and numeric customer id present; `/oauth/token` answered 200
  once and `/oauth/2fa` 200 twice, so that sign-in had a second step; document
  responses from `glovoapp.com` and `www.google.com` were 200. No session was
  written or sent anywhere.
- The same run blocked, among others, `browser-intake-datadoghq.com`,
  `unpkg.com`, `accounts.google.com`, analytics hosts, and the
  `service2`, `service4` and `conn-check` subdomains of `icg-in.com`
  (including a WebSocket). The sign-in completed with them blocked.
- After the run the owner confirmed that the existing linked session still
  answered.
- The repository facts cited below (token store, link flow, consent gate, kill
  switch, caps), read on `main` on 2026-11-29. Deployed state was not observed.

Not verified:

- Which account was used in the run (not recorded). Treat it as an account that
  this network address already knows.
- Whether an account that never used this address is accepted, or repeated
  sign-ins, or many accounts from one address.
- What `icg-in.com` is. It looks like a device-risk or anti-fraud component.
  That is a guess: one web search found no source that ties the domain to a
  vendor. Do not name a vendor until it is identified.
- The path pod, tailnet, forward proxy for web hosts. The run did not use it.
- The cluster architecture. The run was on a local ARM machine.
- Whether a session captured by a headless browser refreshes and keeps working.
- Phone use of any kind. The Android problem in section 10 is read from code.
- Resource figures in section 3 and all effort figures in section 13.
- Whether mctl-api can give a web page on this service a fresh-login token for
  the link audience.

## 2. Goal and user flow

Goal: an approved user with only a phone links or relinks a Glovo account.

Non-goals: basket writes or orders; Google-only or Facebook-only Glovo
accounts; passkeys; a general remote browser; keeping any browser state between
sign-ins; solving or bypassing challenges on the user's behalf; hiding that the
browser is automated.

Flow:

1. A tool answers "account not linked" with the plain address of the `/link`
   page. The address carries no secret and no code.
2. The user opens it in their own browser and signs in to MCTL (fresh login).
   The server sets a short-lived, host-only (`__Host-` prefix), `HttpOnly`,
   `Secure`, `SameSite=Strict` session cookie. This browser sign-in on `/link`
   does not exist today.
3. The page shows the masked MCTL identity, the consent text and two choices:
   "sign in here" and "use the helper on a computer".
4. The user records the remote sign-in consent (and first the link consent,
   if it is not recorded yet; section 9) and presses "sign in here". The server
   checks access, consents (uncached), the switches and the caps, issues a
   ticket and hands the browser over to the runner's own host (section 3.2).
5. The page shows the live view of one server browser on Glovo's login page,
   under an MCTL header that says whose browser this is and who can read the
   input.
6. The user signs in, including any code from e-mail or SMS. Leaving the tab to
   read a code and coming back resumes the same view.
7. The runner captures the session and hands it to the server, which validates
   and stores it as for the helper. The page says "linked to <masked identity>".
8. The browser is destroyed. On any failure nothing is stored, the existing
   link is untouched, and the user may start again within the limits.

## 3. Architecture

```
user's browser
   | TLS
edge and ingress
   |-- connector host ---------> mctl-glovo server (auth, consent, token store)
   |                                  ^  claim, heartbeat, submit (internal)
   '-- separate runner host ---> login runner (one browser, one sign-in)
                                      |
                                      '--> forward proxy (login allowlist) --> Glovo web
```

### 3.1 A separate workload

- The login runner is its own Deployment in its own namespace, with its own
  image (a Chromium headless shell and one small program).
- It has no Vault role, no database credentials, no Kubernetes API access and
  no secret that reads or decrypts anything. Its only credential identifies the
  runner to the server's internal routes.
- Network policy: ingress only from the ingress controller; egress only to the
  server's internal routes, DNS, and the forward proxy. No other pod may reach
  it.
- Restricted pod security profile, non-root, no capabilities, core dumps off,
  no persistent or shared volume. The browser sandbox stays on. The prototype
  runs Chromium with the sandbox off (the library default); whether the sandbox
  works under the restricted profile is an item of experiment E3, and shipping
  without it needs an explicit decision.
- Keystrokes and frames do not pass through the server process, which holds the
  right to decrypt every stored session.
- The runner is served on its own host name, never under a path of the
  connector's host. A cookie path is not a security boundary: a compromised
  runner on the same origin could serve script that calls `/link` with the
  user's session. On a separate origin it receives no cookie of the connector
  host and cannot read its answers. The two hosts may still count as one site,
  so every state-changing route on the connector host also requires its exact
  `Origin`. A separate registrable domain is stronger and is decided in P3.

### 3.2 Binding to the principal and consent

- The ticket is 256 random bits, stored only as a hash with the principal id,
  the consent versions, the expiry and a state. The signed-in page sends it to
  the runner host in the body of a form POST (the page's `form-action` policy
  allows only that host). The runner answers with a host-only (`__Host-`),
  `HttpOnly`, `Secure`, `SameSite=Strict` cookie. The ticket is never in a URL,
  a tool result, a chat or a log.
- One live ticket per principal; a new one revokes the old one. Single use.
- There is one sign-in slot. The server reserves it when it issues the ticket,
  for at most the claim timeout; while it is reserved or leased, another user is
  told it is busy and spends no cap. A new ticket for the same principal
  replaces that principal's unclaimed reservation.
- The runner accepts the form POST only with the exact `Origin` of the connector
  host, so another site cannot post its own ticket into a victim's browser. The
  connector page therefore needs a referrer policy under which browsers send the
  origin; with today's `no-referrer` the header can arrive as `null`.
- On that POST the runner claims the ticket before it sets the cookie or starts
  a browser. The server rechecks switches, access, consents (uncached) and caps,
  marks the ticket claimed (a second claim is refused) and turns the
  reservation into a lease. A refused claim changes nothing in the runner. While
  it holds a claimed ticket, the runner refuses every further POST.
- The WebSocket requires that cookie and the exact `Origin` of the runner host.
  The runner checks both itself, so a reconnect needs no second claim. The
  newest valid socket replaces the older one.
- The runner keeps the ticket in memory only, until the sign-in ends: it needs
  it to check the cookie, to renew the lease and to submit.
- The lease is renewed by a heartbeat from the runner, whose answer also
  carries the switches. Three missed heartbeats, or the hard timeout, end the
  lease on the server: the slot is free, the ticket is dead and a later submit
  is refused. A runner that cannot renew its lease ends the browser. So a
  crashed or killed runner cannot hold the slot.
- While it holds the lease, the runner submits `(ticket, session)` on a
  cluster-internal route that refuses any request with proxy forwarding
  headers. The server derives the principal from the ticket, rechecks the kill switch and consent, applies the
  stored-field filter, makes the validating Glovo call and stores, as in
  [token-store.md](token-store.md) section 4.1. The runner never names a
  principal.
- Because the sign-in starts only from a page the user authenticated on, in the
  same browser, there is no bearer link to forward to a victim. This removes the
  link phishing case T10 for this path.
- New rule: if the principal already has a link and the new session has a
  different Glovo customer id, refuse and ask the user to unlink first.

### 3.3 One browser per sign-in

- A runner process serves exactly one claimed ticket, then exits, whatever the
  outcome. The restarted container has a fresh file system; because there is no
  volume, no cookie, storage or profile survives. A test must prove it.
- This avoids giving any service the right to create pods. The cost is restart
  back-off when sign-ins come close together. If that is unacceptable, one Job
  per sign-in is the alternative, and it needs a separate review of the
  permission to create Jobs.

### 3.4 Limits, concurrency, resources

All values are proposals.

| Limit | Value |
|---|---|
| Concurrent sign-ins | 1; a second user is told it is busy |
| Ticket lifetime and slot reservation before claim | 2 minutes |
| Sign-in hard timeout | 10 minutes |
| Disconnected or idle | end after 3 minutes |
| Rejected Glovo auth answers in one sign-in | 3, then end |
| Sign-ins per principal | 3 per day, 15 minutes after a failure |
| Sign-ins, whole service | 10 per day |
| Input | the prototype's message size and rate caps |

Each start also counts against the existing link attempt caps.

Resource budget (estimate, not measured): request 250m CPU and 512 MiB, limit
1 CPU and 1 GiB, for one runner. It does not fit beside the server within the
server's current limits. Experiment E3 measures it. If it does not fit the
existing nodes, the feature does not ship.

## 4. Where the password, the code and the session go

| Hop | Password and code | Session |
|---|---|---|
| User's keyboard and viewer page | Typed into a field of our page; held in page memory until sent | Never sent to the user |
| TLS to the edge and ingress | Readable to every component that terminates TLS, including a CDN edge if one proxies the host | none |
| Ingress to runner | Plain inside the cluster network unless in-cluster TLS is added (add it, or accept it in writing) | none |
| Runner process and browser | In memory; forwarded as input into the page; echoed in frames (e-mail, a code, the last character of a masked field) | Captured in memory from Glovo's auth answers; cookies in the browser's temporary profile |
| Runner to Glovo | TLS from the browser; the forward proxy sees only host names | Issued by Glovo |
| Runner to server | never | Once, over the internal route (in-cluster TLS as above) |
| Server | never | In memory; filtered to the stored fields; encrypted with the Vault key |
| Database and backups | never | Ciphertext only |
| End of sign-in | Container exits; memory and profile are gone | Runner copy gone with the container |

Never logged, stored, traced or exported, by any component including the edge:
passwords, codes, input messages, keystroke timings, frames, screenshots,
recordings, page content, full URLs or query strings, request or response
headers and bodies, tickets, tokens, e-mail addresses, phone numbers. No HAR,
video, tracing, DevTools port, library debug logging or WebSocket payload
logging. Edge and ingress body logging for the path must be confirmed off.

Logged: event name, outcome from a fixed list, duration, counts, blocked host
name, and the keyed principal digest.

A test with marker values typed into a fake sign-in page must show that no
marker appears in any log, file or response outside the viewer's own frames.
It must fail when a log line that includes input is added.

## 5. Threat model

| # | Threat | Mitigation | Residual |
|---|---|---|---|
| S1 | Runner compromised or its image replaced: reads passwords and sessions of sign-ins that happen during the foothold | Separate workload, minimal image, no decrypt rights, narrow network policy, reviewed releases | High for those users. A password is worse than a token: it may be reused elsewhere |
| S2 | Operator or cluster administrator reads the stream, attaches to the process or deploys a recording build | No recording or debug features exist; agents have no exec rights; changes go through review | Cannot be prevented technically. Disclose it in the consent |
| S3 | Credential stuffing: an approved user tries other people's credentials from our address | Approval gate, concurrency 1, daily and per-sign-in limits, customer id rule, automatic stop on 403, 429 or a challenge | A few guesses per day per approved user. Their block would hit everyone |
| S4 | Look-alike phishing: our domain shows a third party's sign-in and asks for the password; it also trains users to accept such pages | Reached only from a page the user signed in to; MCTL header and plain warning; no Glovo branding on our own elements; no e-mail or chat message links straight to a password prompt | Real. A browser or reputation service may flag the host (assumption), which would affect the whole connector |
| S5 | A copy of our page on another domain collects Glovo passwords | The helper remains the documented default; texts say we never ask for the password outside this page | Not preventable by us |
| S6 | Someone else drives the browser | Cookie-held single-use ticket, exact Origin, one viewer | Malware on the user's own device |
| S7 | The browser used as a general proxy | Default-deny allowlist in the browser and at the forward proxy, no address bar, no modifier keys, no downloads, off-list pages closed, hard timeout | Whatever the allowed hosts permit |
| S8 | Hostile content in the page (compromised third-party script, browser exploit) | Sandbox, restricted pod, nothing else in the profile or pod, one sign-in per container; the viewer receives only images | It sees that user's credentials |
| S9 | Cross-site request or framing against our page | Origin checks, strict cookie, strict CSP, `frame-ancestors 'none'` | Low |
| S10 | Denial of service: one user holds the only slot | Claim timeout, hard timeout, cooldown, per-principal limit | Short unavailability |
| S11 | Glovo challenges or blocks the browser or the address | Section 7 | May end the feature or the service |

## 6. What the browser may reach

Default deny at two layers: request interception in the runner and the forward
proxy's allowlist. The starting list is the one in pull request #4 (Glovo web
and API hosts, image host, reCAPTCHA paths, the consent banner and the
device-risk host it names). Social sign-in hosts stay off.

- The one successful run completed with the hosts of section 1 blocked, so none
  of them is known to be required. One run does not show that blocking them is
  safe for other accounts or over time.
- A host is added only by a reviewed change that says what it is and why. No
  wildcard is added to make a sign-in pass.
- Blocking is for containment, not for evasion (decision O6). If an identified
  anti-abuse component is blocked and sign-ins are then challenged, that is a
  signal to ask the owner, not to work around it.
- Report per sign-in: counts of blocked hosts. A new host name raises a notice.

## 7. Egress, blast radius, containment

All hosted Glovo traffic already leaves through one residential address by owner
decision. Remote sign-in adds web page loads and authentication attempts from an
automated browser to the same address, which is the traffic most likely to
trigger bot protection.

If Glovo blocks the address or flags accounts: every linked user's tool calls
fail; the operator's own use from that connection breaks; and the helper path
does not help, because later calls still leave from that address. Accounts may
be restricted on Glovo's side, which we cannot undo.

A block can also outlast itself. The token store treats a refresh answered with
400, 401 or 403 as a rejected token and sets `needs_relink` at once
(`internal/tokenstore/store.go`, `classifyRefreshErr`). If a block answers 403,
each link is marked as its refresh comes due, and the user has to link again,
which does not work while the block lasts. A 429 is treated as transient.
Whether Glovo blocks with 403, 429 or something else is unknown.

Containment:

1. A second proxy listener for the login browser with its own host allowlist and
   its own access rule. The existing listener stays limited to the API host.
2. An automatic stop: the first 403, 429 or unsolvable challenge on a sign-in
   disables remote sign-in until the owner re-enables it. API traffic for
   existing links keeps its own kill switch.
3. Private alert on every automatic stop, and a count of Glovo 403 and 429
   answers. No such count exists today
   ([c2-operations.md](c2-operations.md) section 7); it is a prerequisite.
4. Limits of section 3.4.
5. A documented first response to an address-wide 403: the kill switch, which
   stops refreshes. It costs less than losing every link, but dropping a cached
   client that holds an unsaved refresh still loses that account
   ([token-store.md](token-store.md) section 6). Telling an address block apart
   from one rejected token automatically is a design item for P3; it matters
   already today, without remote sign-in.

An alternative is a different egress address for sign-ins. It reduces the shared
risk of sign-in traffic, but the session would be created on one address and
used from another, which may itself look suspicious (assumption), and it needs a
second uplink. Not recommended now.

## 8. Kill switch and rollback

- Deploy switch, default off: no runner, no runner host, no page option.
- Runtime switch for remote sign-in alone, read at ticket issue, claim and
  submit, and every few seconds during a sign-in. Unreadable means off.
  Flipping it ends the running browser.
- The existing C2 kill switch also stops remote sign-in.
- Rollback: switch off, remove the runner host route, scale the runner to
  zero. The helper
  path is unchanged. Sessions already linked stay valid.
- Each link records how it was made (helper or remote), so that after a
  suspected runner compromise the affected links can be erased and those users
  told to change their Glovo password and sign out other sessions. We cannot
  revoke a Glovo session. The database change is forward only.
- Any production action in this section needs its own owner decision, as in the
  operations runbook.

## 9. Consent

The current text (`c2-link-v3`) describes the stored session. It does not say
that a password passes through MCTL. Remote sign-in must not ship under it.

| Option | Effect |
|---|---|
| A. New single version `c2-link-v4` with the added text | The consent gate admits only the exact current version. From the release until each user consents again, their tool calls are refused and no link code is issued. mctl-api and mctl-glovo must release the same version; during a mismatch nobody is admitted. Stored sessions are not deleted, and a code search shows the keepalive does not read consent, so it would keep refreshing them. Whether re-consent keeps the user's access approval and slot is unverified. |
| B. Keep `c2-link-v3`; add a second, separate consent, for example `c2-remote-signin-v1` (recommended) | Existing users are not interrupted. Only the person who chooses remote sign-in records it. Needs a second record and read in mctl-api and a second check at ticket issue, claim and submit. Withdrawing it stops remote sign-in without removing the link. |

Both options need a change in both repositories, mctl-api first. Draft text
(added paragraphs, to be checked by the legal read):

> Signing in on this page runs a web browser on an MCTL server. You type your
> Glovo password or sign-in code into that browser through this page. What you
> type travels over the internet to MCTL's systems and the network providers
> that handle MCTL's connections, and is readable there while it is passed on to
> Glovo.
>
> MCTL does not save or log your password, your codes, what you type or pictures
> of the page, and deletes the browser when the sign-in ends. The people who
> operate the service are nevertheless technically able to see them while you
> sign in.
>
> Glovo sees this sign-in coming from a network address that MCTL uses for all
> linked accounts, not from your device. MCTL has no agreement with Glovo. Glovo
> may refuse the sign-in, ask for extra checks, or restrict your account.
>
> You do not have to use this page. The glovo-link helper on your own computer
> signs in without your password or codes passing through MCTL.

## 10. Pull request #4: keep, rewrite, drop

Pull request #4 was written for the owner-only gateway on one machine: one user,
a session file, loopback only. It has no hosted principal binding, token store,
consent or deployment, and its branch is far behind `main`.

Keep (as design and test cases): the screencast of one tab instead of a remote
desktop; the input protocol with field-by-field validation and caps; the request
allowlist and its classes; the viewer security headers; one browser per attempt
with a hard timeout; "unexpected browser exit is a failure".

Rewrite:

- The runner in Go, building on `cmd/glovo-link` (DevTools over a pipe, the
  exact-origin capture, the required fields), so that there is one capture
  implementation. Add screencast, input and request interception, and check
  that interception also covers popups, workers and WebSockets.
- Text input. The viewer handles only `insertText`, replacement, paste, delete
  and line breaks; Android keyboards send composition events, so typed text is
  likely lost (from code, not tested). Replace per-keystroke forwarding with a
  real input field on our page that matches the focused remote field (e-mail,
  password, one-time code), with autocorrect and capitalisation off, and sends
  the value when confirmed.
- Password managers. A credential saved for Glovo's own domain is not offered on
  our domain, by design of password managers, and it should not be worked
  around. The user can copy and paste into the real field; paste must work and
  is tested. Passkeys cannot work. Say this on the page.
- Layout: handle rotation and the on-screen keyboard; the prototype fixes the
  viewport at the first connection.
- Reconnect after the tab was in the background.

Drop: the session file, the reload marker, the gateway proxy contract, the
handling of the host's browser-killing job, social sign-in options, and storing
the customer's name or e-mail address.

If this design is accepted, close pull request #4 with a pointer here. The local
experiment harness stays uncommitted: it depends on the prototype's modules, it
is throwaway, and section 11 describes what it must measure.

## 11. Staged plan and gates

O1 is answered before any experiment, and O8 before E1. No product code before
E1 to E5 pass and O1 to O8 are answered. No person other than the owner uses
the product before the legal read of O2. Every real sign-in is typed by the
account's owner. Common stop rule: a 403, a 429, a
challenge that cannot be completed, a Glovo notice to an account, or the
existing link ceasing to answer stops all experiments and goes to the owner.
After each real sign-in, check that the existing link answers.

| Stage | Question and method | Pass | Fail |
|---|---|---|---|
| E0 | Done 2026-11-29: one sign-in, local container | Passed (section 1) | |
| E1 | Second account that never used this address, with consent (O8), same setup, at most 2 attempts | Captured with all four fields; no block; existing link answers | Refused with correct credentials (confirmed by signing in the usual way) |
| E5 | Session life, owner's account. Feed a captured session to `glovo-link -session -`, so it goes through the existing upload; this replaces the live link, and relinking with the helper is the rollback | Reads work after 1 hour, 24 hours and 7 days; keepalive refreshes; no `needs_relink` | The link needs relinking, or reads fail while a helper-made link works |
| E2 | Phone. First against a fake sign-in page on iOS Safari and Android Chrome, reachable only over a private network; then at most 1 real sign-in on each | 20 of 20 field entries exact on each, with autocorrect, paste and backgrounding; real sign-in under 3 minutes | Lost or changed characters, or the sign-in cannot be completed |
| E4 | Repetition: 5 sign-ins over 7 days, at most 1 a day, both accounts | At least 4 of 5; no block; no growth of challenges | Any stop-rule event, or 2 failures |
| E3 | Server shape: amd64, restricted pod profile, sandbox on, through the login proxy listener. A one-off pod with no public route; this changes the cluster and the proxy and needs its own owner decision | Sign-in captured; peak memory within 1 GiB; sandbox works; only allowed hosts reached; nothing left after exit | Blocked on amd64 or through the proxy, or does not fit |

Order: E1, E5, E2, E4, E3. E3 is last because it alone touches production.
The existing harness covers E1; E5 and E2 need small throwaway changes to it,
reviewed before the owner runs them, because E5 hands a live session to a pipe
and E2 exposes the viewer beyond loopback.

Product stages after the gates, each its own pull request, dark behind a switch:
P1 runner and viewer against fakes, with the marker and isolation tests; P2
consent, browser sign-in on `/link`, tickets and internal routes (mctl-api and
mctl-glovo); P3 workload, network policy, proxy listener, 403 and 429 counting
and alerts (mctl-gitops); P4 security review, then the owner alone for two
weeks; P5 a second person, then the cohort, each by a new owner decision.

## 12. Relation to D4 and other documents

D4 (2026-11-23) chose the helper and parked the browser extension. Section 1 of
that document lists mobile linking as a non-goal. Accepting this design would
amend both: the helper stays, remote sign-in is added, and the extension stays
parked. The extension remains the option in which the password never leaves the
user's browser, but it does not serve a phone-only user on the common mobile
browsers (assumption: extension support there is limited).

On acceptance, update in the same change set as P2: self-service-onboarding.md
(D4, non-goals, texts), token-store.md (the second link path and threats), the
operations runbook (switches, stop, alerts), and the repository's `CLAUDE.md`,
whose statement that the service never calls the real Glovo API no longer
describes the hosted service.

## 13. Effort (estimate)

These are estimates with wide error bars, in working days of agent-assisted
work, without review waiting time or the legal read.

| Part | Estimate |
|---|---|
| Experiments E1 to E5 | 3 to 5 days over 2 to 3 weeks, plus about 3 hours of the owner |
| P1 runner and viewer | 6 to 10 days |
| P2 consent, sign-in on `/link`, tickets | 5 to 8 days |
| P3 workload, network, proxy, alerts | 3 to 4 days |
| P4 security review and fixes | 3 to 5 days |
| Total | 20 to 32 days |

Ongoing: browser image updates, and breakage whenever Glovo changes its sign-in
page or protection.
