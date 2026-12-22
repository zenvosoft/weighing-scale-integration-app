# Weighing Scale Integration App

Saves weights from scales directly to production records. The operator sees the live weight against the limits of the recipe and records it with one button. Gross, tare, net, lot, scale, person and time are kept together, and nobody writes a number down.

**Status:** compiled with Go 1.27.5 and checked on Windows on 22 December 2026 by unit tests and an automated run
through its pages, forms and API with test data. The connection was checked against the practice scale inside the
application only, not against a real scale or serial device server. It has not been used in production.

## Features

- Scales over raw TCP, directly or through a serial device server. The application asks for the weight, or the scale sends by itself.
- Three text formats: SICS (`S S 100.00 g`), comma (`ST,GS,+0012.345kg`), and a plain number with unit.
- A scale without a network connection can be served by another program that sends its weights to the API.
- Recipes with quantities and separate limits below and above, in versions. Each order keeps its own copy.
- Live weight on the order page with a bar for the allowed range, and the total that the record would give.
- The page suggests the smallest scale that carries the quantity and is fine enough for the limits.
- Tare from a list of containers, from an empty container weighed on the scale, or already taken off by the scale.
- No record while the load moves, on overload, below zero, below the smallest load, or when the last weight is too old.
- The same load cannot be recorded twice: the scale must be empty between two records.
- Lots per material, required or optional.
- A production lead can accept a quantity outside the limits, with a reason.
- Weights are never changed. A wrong one is made void with a reason and stays visible.
- Checks with a test weight, and the end of the calibration. A scale with a missing or failed check is blocked.
- Weights typed by a production lead when a scale cannot send, marked as typed. This can be turned off.
- Finished containers are weighed too, which gives the yield of each batch.
- Report of material use against target, yield, and scale checks, with CSV export. Printable ticket for each weight.
- Practice scale inside the application, to try everything before a scale is connected.
- Material import from CSV.

## Rules and formulas

- **Net** = gross − tare. When the scale sends a net weight, no second tare is allowed.
- **Quantity in an order** = quantity in the recipe × batch size ÷ batch size of the recipe.
- **Limits** = quantity × (1 − percent below ÷ 100) to quantity × (1 + percent above ÷ 100). They apply to the total of all weights of the ingredient.
- **Fine enough:** half of the allowed range must be at least one division of the scale. The number of divisions is a setting.
- **Deviation** = (weighed − target) ÷ target.
- **Yield** = finished product ÷ ingredients. Reports leave out orders without finished product.
- **Check passed:** the difference between display and test weight is not larger than the allowed difference of the scale.
- **Empty** means not more than the smallest net weight or two divisions, whichever is larger, plus the container whose tare is stored.
- **Units:** weights are stored in kilograms, rounded to a milligram. 1 lb = 0.45359237 kg.
- Making a weight void also cancels an acceptance of its ingredient, because the total is a different one.

<!-- included -->
## Included in the application

- Setup page that creates the first administrator with a one-time code from the console
- Users with four roles, password change and an administrator page to manage them
- API tokens with their own role, which can be revoked at any time
- Audit trail of changes, with who, when and what
- Download of a backup of all records from the browser
- Pages that adapt to phones, tablets and wide screens, and a print layout
- One program file with all pages inside: no database server, no Node.js, no Docker, no third-party packages
<!-- /included -->

## Run

Needs Go 1.24 or later and nothing else.

    go run .

Open http://127.0.0.1:8041 and enter the setup code printed in the terminal.

| Variable | Default | Meaning |
|---|---|---|
| `ADDR` | `127.0.0.1:8041` | listen address |
| `DATA_DIR` | `data` | data folder; one running copy per folder |
| `TLS_CERT`, `TLS_KEY` | – | serve HTTPS |
| `COOKIE_SECURE` | – | set to `true` behind an HTTPS proxy |

## First steps

1. Turn on the practice scale in the settings (for example port 4305) and add a scale with the address `127.0.0.1` and that port.
2. Add materials and containers, and write a recipe.
3. Plan an order, put a load on the practice scale, and record it.
4. Add the real scale. Capacity and division are on its plate; format and command are in the manual of the indicator. Compare the display with the page at zero, with a small load and with a large load.
5. Enter the test weight, the allowed difference and the time between checks. Take these values from your quality rules.

<!-- pages -->
## Pages

| Page | Address | Lowest role |
|---|---|---|
| Dashboard | `/dashboard` | Viewer |
| Orders | `/orders` | Viewer |
| Weights | `/weights` | Viewer |
| Scales | `/scales` | Viewer |
| Recipes | `/recipes` | Viewer |
| Materials | `/materials` | Viewer |
| Containers | `/containers` | Viewer |
| Reports | `/reports` | Viewer |
| Practice scale | `/practice` | Viewer |
| Settings | `/settings` | Production lead |
| Users | `/admin/users` | Administrator |
| API tokens | `/admin/tokens` | Administrator |
| Audit trail | `/admin/audit` | Administrator |
| Download backup | `/admin/backup` | Administrator |
| Public start page | `/` | none |
| Health check | `/healthz` | none |
<!-- /pages -->

## Roles

| Role | Can do |
|---|---|
| Viewer | see everything, export |
| Weighing operator | plan and close orders, record weights, take tare, check scales, make own weights void |
| Production lead | also scales, recipes, materials, containers, settings, typed weights, accept outside the limits, make any weight void, open closed orders again |
| Administrator | also users, API tokens, audit trail, backup |

## API

    TOKEN=...
    BASE=http://127.0.0.1:8041/api/v1

    # another program passes on what a scale shows, as text or as a value
    curl -X POST $BASE/scales/BENCH/reading -H "Authorization: Bearer $TOKEN" -d '{"raw":"ST,GS,+0243.0 g"}'
    curl -X POST $BASE/scales/BENCH/reading -H "Authorization: Bearer $TOKEN" -d '{"value":243,"unit":"g","stable":true}'

    # record the weight that is on a scale now
    curl -X POST $BASE/orders/B00002/weights -H "Authorization: Bearer $TOKEN" \
      -d '{"material":"SALT","scale":"BENCH","container":"PAIL","lot":"L-17"}'

    # finished product, with the tare that was taken on the scale
    curl -X POST $BASE/orders/B00002/weights -H "Authorization: Bearer $TOKEN" \
      -d '{"finished":true,"scale":"FLOOR","use_tare":true,"lot":"IBC-7"}'

    # plan an order with the current recipe of a product, and read it back
    curl -X POST $BASE/orders -H "Authorization: Bearer $TOKEN" -d '{"number":"4711","product":"JAM","batch_kg":250}'
    curl $BASE/orders/4711 -H "Authorization: Bearer $TOKEN"

    # records for the ERP system: new ones, and those made void later
    curl "$BASE/weights?after_id=1200" -H "Authorization: Bearer $TOKEN"
    curl "$BASE/weights?void_since=2026-12-22T06:00:00Z" -H "Authorization: Bearer $TOKEN"

A weight that cannot be recorded gives 422 with `{"error":"..."}`. One answer holds at most 500 records; `more` says whether to ask again with the last `id`.

<!-- endpoints -->
### All API endpoints

| Method | Address | Lowest role |
|---|---|---|
| GET | `/api/v1/scales/{code}` | Viewer |
| POST | `/api/v1/scales/{code}/reading` | Weighing operator |
| POST | `/api/v1/orders` | Weighing operator |
| GET | `/api/v1/orders/{number}` | Viewer |
| POST | `/api/v1/orders/{number}/weights` | Weighing operator |
| GET | `/api/v1/weights` | Viewer |
<!-- /endpoints -->

## Limits

- Not tested with a real scale. Indicators differ in small details even within one format. Compare display and page before you rely on them.
- Only raw TCP is supported. There is no direct serial port, USB, Modbus, PROFINET or EtherNet/IP; use a serial device server or the API.
- The application reads weights. It does not set a scale to zero, does not tare it, and does not control valves or feeders. It is not a safety function.
- This is not an approved weighing instrument or an alibi memory. Whether weights used for trade, for prepacked goods or for regulated products may be processed like this depends on your national rules. Ask your weights and measures authority.
- Test weights, allowed differences, smallest loads and limits are settings. The application does not know the right values for your scale or product.
- Records and the audit trail cannot be changed in the application, but this is not a validated system for regulated production, and there are no electronic signatures.
- Quantities are not corrected for potency, moisture or air buoyancy, and there is no stock keeping by lot.
- When several people weigh on the same scale, the page cannot know whose load is on it.
- All records are held in memory, which suits some hundreds of thousands of weights. There is no page to delete old records.

<!-- zenvosoft -->
## Data and security

- Data is stored in the data folder. Every change is written to disk before it is confirmed, and replayed after a crash.
- Passwords are stored as salted PBKDF2-SHA256 hashes with 600,000 rounds. API tokens are stored as hashes only.
- Sign-in is blocked for a few minutes after repeated wrong passwords, and sessions end after 12 hours.
- Forms are protected against cross-site requests, and pages are sent with a content security policy.
- The server listens on this computer only until you change `ADDR`. Turn on HTTPS before you use it over a network.
- To restore the records, save the backup as `snapshot.json` in an empty data folder and start the application. Files that the application keeps outside its records, where it has any, must be copied separately.

## Project layout

    main.go                 settings and start
    internal/domain/        records, business rules and calculations
    internal/handlers/      pages, forms, CSV exports and JSON API
    internal/platform/      storage, sign-in, audit trail and web server
    ui/templates/           HTML pages
    ui/static/              styles

Build one program file with `go build -trimpath -o bin/ .`

## About Zenvosoft

[Zenvosoft](https://www.zenvosoft.com) provides engineering and technology services for small and medium
businesses, with 20+ years of experience in software, automation and IT projects. We start with the work
your team does today, agree on a measurable result, and hand over code and documentation your team can maintain.

**What we do**

- [AI engineering](https://www.zenvosoft.com/services/ai-solutions)
- [Factory automation](https://www.zenvosoft.com/services/factory-automation)
- [Custom software](https://www.zenvosoft.com/services/custom-software-development)
- [Business automation](https://www.zenvosoft.com/services/business-process-automation)
- [Cloud and DevOps](https://www.zenvosoft.com/services/cloud-devops)
- [Data and analytics](https://www.zenvosoft.com/services/data-engineering-analytics)
- [Managed IT and security](https://www.zenvosoft.com/services/managed-it-cybersecurity)
- [Digital platforms](https://www.zenvosoft.com/services/commerce-digital-platforms)
- [SEO, technical SEO and AEO](https://www.zenvosoft.com/services/seo-technical-seo-aeo)

## Contact

Do you want this application adapted to your site, connected to your machines or ERP, or installed for you?

- Contact page: https://www.zenvosoft.com/contact
- Email: [hello@zenvosoft.com](mailto:hello@zenvosoft.com)
- Website: https://www.zenvosoft.com

## Contributors

Designed, written and maintained by **Zenvosoft**.

Copyright 2026 Zenvosoft.
<!-- /zenvosoft -->
