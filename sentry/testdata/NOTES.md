# Sentry API shapes used by the tests

The tests build these response shapes in code; no real responses are
committed (real responses hold user, org and request data). The shapes come
from a self-hosted Sentry read with a read-only user token (scopes
event:read, org:read, project:read). Organization auth tokens only get
org:ci and cannot read issues.

All paths are under `/api/0/organizations/<org>`.

- `GET /shortids/<SHORT-ID>/` → `{"groupId": "100123", "projectSlug": …}`.
- `GET /issues/<id>/` → `shortId`, `title`, `culprit`, `level`, `status`,
  `issueCategory` (`error`, `db_query`, …), `count` (a string), `userCount`,
  `firstSeen`, `lastSeen`, `permalink`, `project.slug`.
- `GET /issues/?project=<id>…&environment=<env>&query=&sort=date|freq|new&start=&end=&limit=`
  → a list of the same rows. `project` takes numeric IDs; find them with
  `GET /projects/?query=<slug>` (a substring search: match the slug exactly).
- `GET /issues/<id>/events/latest/?environment=<env>` → the latest event in
  that environment; 404 `No matching event found` when the issue has none
  there.
  - `release.version`: for example `example-backend@1.2.3+1a2b3c4`; the
    part after `+` can be the deployed commit.
  - `contexts.trace.trace_id`: 32 hex, equal to `otelTraceID` in the logs for
    events inside a request. Background jobs have a trace ID that is not in
    the logs (their log lines have `otelTraceID: "0"`).
  - `entries[]`: `exception` (`values[].type`, `value`,
    `stacktrace.frames[]` with `filename`, `lineNo`, `function`, `inApp`),
    `message` (`formatted`), `breadcrumbs` (`values[]`), `request` (`method`,
    `url`, `headers`, `cookies`), `spans`.
  - `user` (email, IP) and `request.headers`/`cookies`: never shown.
  - Performance events (`type: transaction`) have no `dateCreated` (use
    `dateReceived`) and keep their details in `occurrence`:
    `evidenceDisplay[]` (`name`, `value`, for example `Offending Spans`) and
    `evidenceData` (`parentSpan`, `numPatternRepetitions`,
    `numberRepeatingSpans`, `repeatingSpansCompact`, span IDs).
- `GET /trace-meta/<trace_id>/?statsPeriod=` → `errorsCount`,
  `performanceIssuesCount`, `spansCount` (a float).
- `GET /trace/<trace_id>/?statsPeriod=&project=-1` → a list of root nodes.
  A node is `event_type: span` (`op`, `description`, `duration` in ms,
  `start_timestamp`/`end_timestamp` in s, `project_slug`, `is_transaction`,
  `errors[]`, `children[]`) or `event_type: error` (`short_id`, `level`,
  `description`, `culprit`). A service without performance data has only
  error nodes.
- `/events-trace-light/` does not exist on the version the shapes come from (404).
