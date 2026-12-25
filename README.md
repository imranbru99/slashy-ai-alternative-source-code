<p align="center"><img src="web/static/icon.svg" width="72" alt="Countersign logo"></p>
<h1 align="center">Countersign: Slashy AI alternative in Go</h1>
<p align="center">A self-hosted desk for a team's actions in its own systems: short commands, the exact request on a slip, approvals, chains and a complete log.<br>Full source code: public site, user panel, team roles, billing, support desk and admin.</p>

![A slip that shows an invoice request before it is sent](docs/screenshots/slip.jpg)

## What it does

Type `/invoice client=Osei amount=120`. Countersign checks the values, looks up the client and writes a **slip**: the address, the values and the body, exactly as they would be sent. You read it and say yes. The answer comes back to the same slip, and the slip stays in the log.

Commands that only read, such as `/stock below=20`, run at once and show a table.

- **Command line on the desk** with completion for words, fields and choices from the other system. The same command also opens as a form
- **Connections** from an OpenAPI 3 file (JSON or YAML) or by hand. A manager picks the few operations that people need, and gives them names, help, defaults, choices and the columns to show
- **Signing in** to other systems with a bearer token, a key in a header, user name and password, or OAuth 2 client credentials
- **Two people** for commands marked as risky. The second yes needs a manager or an owner, and never comes from the person who gave the first
- **Standing approvals**: a yes in advance, up to an amount, a number a day, a sum a day, for one person or one value, until a date
- **Chains** of up to eight commands. `{1.total}` takes a value from the answer of the first step. Each change waits for a yes of its own or needs a standing approval
- **Taking back** where the other system has an opposite operation, and a **dry run** that sends nothing
- **Schedules** and signed **incoming events**, which write slips and wait like everything else
- **Notices** that can hold back changes during an outage, and **runbooks** next to the command they explain
- **Log** with who, what, when, answer code and duration, as CSV too. Values and answers are deleted after a time you choose
- **Export and import** of a connection without its secrets
- **Practice system** inside of the application, with orders, clients, stock and invoices. It can lose an answer or refuse a request on purpose, so you can see what happens then

## When something goes wrong while sending

| What happened | What the slip says | What Countersign does |
| --- | --- | --- |
| No connection was made | Not done | Nothing was sent |
| The request left, no answer came | Unknown, please check | Waits for a person, never sends again by itself |
| The answer was 408, a 5xx code or a redirect | Unknown, please check | The same |
| The answer was another 4xx code | Not done | Shows the reason |
| The server stopped in the middle | Unknown, please check | The same, after the restart |
| Two people press yes at the same moment | Sent | One request leaves |

For a command with a sending key (such as `Idempotency-Key`), a person can send an unknown request once more with the same key, within a day. Only reading is repeated automatically, up to three times.

## What keeps it safe

- The slip has a fingerprint of the request. If the command or the connection changes while it waits, the slip becomes invalid
- Secrets are stored encrypted, belong to one host, and are dropped when the address changes. Redirects to another host are not followed
- Values stay in their place: they cannot change the path, add a header or start another field
- Text in answers and events is data. It is shown or put into a field once, and never read as a command
- Fields can be marked as hidden. Their values are sent, but are not shown, logged or exported
- OpenAPI files are read with limits for size, depth and repetition, and nothing that they refer to is fetched

## Screenshots

| Desk with completion | A chain |
| --- | --- |
| ![Desk](docs/screenshots/desk.jpg) | ![Chain](docs/screenshots/chain.jpg) |
| **Unknown outcome** | **Second yes** |
| ![Unknown](docs/screenshots/unknown.jpg) | ![Second yes](docs/screenshots/second.jpg) |
| **Form with a runbook** | **Log** |
| ![Form](docs/screenshots/form.jpg) | ![Log](docs/screenshots/log.jpg) |
| **Command editor** | **Standing approvals** |
| ![Command](docs/screenshots/command.jpg) | ![Standing approvals](docs/screenshots/standing.jpg) |
| **Practice system** | **Public site** |
| ![Practice system](docs/screenshots/practice.jpg) | ![Home](docs/screenshots/home.jpg) |
| **Billing** | **Administration** |
| ![Billing](docs/screenshots/billing.jpg) | ![Administration](docs/screenshots/admin.jpg) |

## From a script

```bash
curl -X POST http://127.0.0.1:8080/api/v1/commands/invoice \
  -H "Authorization: Bearer $API_KEY" \
  -H "Content-Type: application/json" \
  -d '{"fields": {"client": "Osei Interiors", "amount": "120"}}'
```

The answer has the slip and its address. A key can start commands, but it can never give a yes. The page `/docs` of your installation has more examples, including one for signing events.


## Business features in every workspace

| Area | What is included |
| --- | --- |
| Public site | Home, features, pricing, about, FAQ, blog, contact, status, API docs, terms, privacy, sitemap |
| Accounts | Sign-up, sign-in, password reset, device list, rate limits |
| Teams | Several workspaces per user, email invitations, seat limits |
| Billing | Plans with enforced limits, invoices, manual payment approval, Stripe Checkout with signed webhooks |
| Support | Ticket threads between customers and staff |
| API | REST API, scoped keys (read-only or read and write), 120 requests a minute per key |
| Data | Search, filters and CSV export in every module |
| Administration | Users, workspaces, invoices, support desk, messages, blog, email log, audit log, settings |
| Live updates | Notifications over server-sent events |

## Roles

| Role | Access |
| --- | --- |
| Owner | Everything in the workspace, including plan and payments |
| Manager | Connections, commands, chains, standing approvals, notices, the second yes, the whole log, team, API keys, model connection |
| Editor | Start commands that change something, give the first yes, schedules, incoming events, runbooks |
| Viewer | Start commands that only read, see and export their own part of the log |
| Support (platform) | Users and workspaces (read), tickets, contact messages |
| Administrator (platform) | The whole installation |

## Quick start

You need Go 1.27 or newer, or Docker.

```bash
git clone https://github.com/imranbru99/slashy-ai-alternative-source-code.git
cd slashy-ai-alternative-source-code
go run . -demo
```

Open http://127.0.0.1:8080 and sign in with `owner@demo.test` and `demo-pass-2026`. The same password works for `admin@`, `support@`, `manager@`, `editor@` and `viewer@demo.test`. The `-demo` flag is for local testing only.

### Production

```bash
cp .env.example .env
# set BASE_URL, ADMIN_EMAIL and ADMIN_PASSWORD in .env
docker compose up -d --build
```

Put a reverse proxy with HTTPS in front of port 8080 and set `TRUST_PROXY=true` in `.env`, so that limits count each visitor and not the proxy. The proxy has to add the visitor's address to `X-Forwarded-For`, and port 8080 should be reachable only through it. Back up the `data` volume: it holds the database and the encryption key.

## Connecting a language model

Only the field for a whole sentence needs a language model. It works with any service that offers an OpenAI-compatible chat interface, including Ollama and similar programs on your own hardware. Without one, every other part works, and the desk says what is missing.

The model gets the sentence and the names, help texts and fixed choices of the commands that this person may use. It gets no secrets, no addresses, no choices that were looked up and no answers of other systems. What it returns fills a form. Tests ran against a stand-in, not against a real model, so try how well yours picks commands.

Set it for the whole server with `LLM_BASE_URL`, `LLM_API_KEY` and `LLM_MODEL`, or per workspace under **Settings**. Keys are stored encrypted with AES-GCM.

## Systems on your own network

By default, connections and workspace models cannot reach private addresses. The check happens at the moment of connecting, so a name that suddenly points elsewhere does not help. Set `ALLOW_PRIVATE_NETWORK=true` if your systems are on a private network and you trust every manager of every workspace.

## Technology

- Go with the standard library HTTP server, router and templates
- SQLite in WAL mode through a pure Go driver, so there is no CGO and no separate database
- Server-rendered pages with a small amount of plain JavaScript, no front-end build step
- One binary with every template and asset embedded
- PBKDF2 password hashing, cross-origin request protection, content security policy, private-address blocking for outgoing requests

```
main.go              start-up and shutdown
internal/platform    accounts, roles, billing, support, administration, module engine
internal/agent       model client and network safety
internal/action      commands, fields, requests, answers
internal/openapi     reading OpenAPI files as untrusted input
internal/app         slips, sending, approvals, chains, schedules, events, practice system
web                  templates, styles, scripts
```

Run the checks with `go vet ./... && go test ./...`.

## Known limits

- **Not tested against any real outside service.** The tests use the built-in practice system and test servers made for the purpose. There are no ready connections to named services.
- OpenAPI 3.0 and 3.1 can be read, Swagger 2.0 cannot. Operations that need file uploads or references to other files are listed, but cannot be offered. Up to 600 operations and 3 MB in one file.
- No sign-in in the name of a single person (OAuth authorization code), no signed requests such as AWS uses, no client certificates.
- An answer can have 1 MB. Files in answers are not kept. Only the first page of a list is shown.
- A sending key helps only if the other system honors it. A command without one is never sent again.
- Marked values and stored secrets are covered when the other system repeats them as they are. If it repeats them in a changed form, such as a hash, that cannot be noticed.

- One server process per database. SQLite suits small and medium teams, not multi-server clusters.
- Paid plans last one month and are renewed by a new payment. There is no automatic card renewal.
- The Docker files are provided as a starting point and were not run in the release checks.
- Stripe and email need your own accounts and keys. Test them with your credentials before launch.
- The terms and privacy pages are templates and need legal review.

## License

[MIT](LICENSE)

Countersign is an independent project. It is not connected to Slashy, and the name is used only to describe what kind of product this is an alternative to. No code, texts or images of Slashy were used.

## Contact

Built and maintained by **Imran Ahmed**. For custom development, installation, integrations or a tailored version of this project:

- Contact: https://imrandev.bd/contact
- Website: https://imrandev.bd
- GitHub: https://github.com/imranbru99
