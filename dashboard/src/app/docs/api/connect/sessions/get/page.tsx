"use client";

import Link from "next/link";
import { EnumValues, type ApiFieldItem } from "../../../_components/doc-components";
import { SingleEndpointReferencePage } from "../../../_components/single-endpoint-page";

const AUTH_FIELDS: ApiFieldItem[] = [
  { name: "Authorization", type: "Bearer <token>", meta: "In header", description: "Workspace API key." },
];
const PATH_FIELDS: ApiFieldItem[] = [
  { name: "session_id", type: "string", description: "Connect session ID such as cs_abc123." },
];
const RESPONSE_200_FIELDS: ApiFieldItem[] = [
  { name: "error_code", type: "string", description: "Present after an OAuth callback failure. account_ownership_conflict means an existing connection cannot be reassigned. No other user's identifiers are disclosed." },
  { name: "failed_at", type: "string", description: "Timestamp of the latest failed OAuth callback. Terminal failures return status=failed; create a new session to retry. Actionable Facebook Page permission/selection failures remain pending and retryable with these error details until completion or expiry." },
  { name: "id", type: "string", description: "Connect session ID." },
  { name: "status", type: "string", description: <>Session lifecycle state.<EnumValues values={["pending", "completed", "expired", "cancelled", "failed"]} /></> },
  { name: "managed_account_id", type: "string | null", description: "Resulting UniPost account when the flow completes. Match this ID in GET /v1/accounts to verify external_account_id (native YouTube channel ID), profile_id, platform and external_user_id. HTTP 200 means the session was retrieved, not that authorization succeeded." },
  { name: "completed_social_account_id", type: "string | null", description: "Alias of managed_account_id for completed sessions." },
  { name: "external_user_id", type: "string", description: "Your user identifier associated with the flow." },
  { name: "expires_at", type: "string", description: "Expiration timestamp for the hosted session. Pending sessions expire after 30 minutes." },
];
const ERROR_FIELDS: ApiFieldItem[] = [
  { name: "error.code", type: "string", description: 'Usually "UNAUTHORIZED" or "NOT_FOUND".' },
  { name: "error.normalized_code", type: "string", description: 'Lowercase alias such as "unauthorized" or "not_found".' },
  { name: "error.message", type: "string", description: "Human-readable error message." },
  { name: "request_id", type: "string", description: "Request identifier for debugging and support." },
];
const SNIPPETS = [
  {
    lang: "curl",
    label: "cURL",
    code: `curl "https://api.unipost.dev/v1/connect/sessions/cs_abc123" \\
  -H "Authorization: Bearer $UNIPOST_API_KEY"`,
  },
  {
    lang: "js",
    label: "Node.js",
    code: `import { UniPost } from "@unipost/sdk";

const client = new UniPost();

const session = await client.connect.getSession("cs_abc123");
console.log(session.status);`,
  },
  {
    lang: "python",
    label: "Python",
    code: `from unipost import UniPost

client = UniPost()

session = client.connect.get_session("cs_abc123")
print(session["data"]["status"])`,
  },
  {
    lang: "go",
    label: "Go",
    code: `package main

import (
  "context"
  "fmt"
  "log"

  "github.com/unipost-dev/sdk-go/unipost"
)

func main() {
  client := unipost.NewClient()

  session, err := client.Connect.GetSession(context.Background(), "cs_abc123")
  if err != nil {
    log.Fatal(err)
  }

  fmt.Println(session.Status)
}`,
  },
  {
    lang: "java",
    label: "Java",
    code: `import dev.unipost.UniPost;

UniPost client = new UniPost();

var session = client.connect().getSession("cs_abc123");
System.out.println(session.get("status").asText());`,
  },
];
const RESPONSE_SNIPPETS = [
  {
    lang: "json",
    label: "200",
    code: `{
  "data": {
    "id": "cs_abc123",
    "status": "completed",
    "managed_account_id": "sa_twitter_123",
    "completed_social_account_id": "sa_twitter_123",
    "external_user_id": "user_123",
    "expires_at": "2026-04-22T18:00:00Z"
  }
}`,
  },
  {
    lang: "json",
    label: "404",
    code: `{
  "error": {
    "code": "NOT_FOUND",
    "normalized_code": "not_found",
    "message": "Connect session not found."
  },
  "request_id": "req_123"
}`,
  },
];

export default function GetConnectSessionPage() {
  return (
    <SingleEndpointReferencePage
      section="accounts"
      title="Get connect session"
      description={
        <>
          Returns the current status of a hosted Connect session. Subscribe to
          the <code>account.connected</code> webhook for production completion
          handling; use this endpoint for local development, CLI demos, or
          fallback polling.
        </>
      }
      method="GET"
      path="/v1/connect/sessions/:session_id"
      requestSections={[
        { title: "Authorization", items: AUTH_FIELDS },
        { title: "Path Params", items: PATH_FIELDS },
      ]}
      responses={[
        { code: "200", fields: RESPONSE_200_FIELDS },
        { code: "401", fields: ERROR_FIELDS },
        { code: "404", fields: ERROR_FIELDS },
        { code: "500", fields: ERROR_FIELDS },
      ]}
      snippets={SNIPPETS}
      responseSnippets={RESPONSE_SNIPPETS}
    >
      <section className="api-field-section">
        <h2 className="api-field-section-title">Polling behavior</h2>
        <p>
          Poll only until the session reaches a terminal state:{" "}
          <code>completed</code>, <code>failed</code>, <code>expired</code>, or <code>cancelled</code>.
          New sessions expire after 30 minutes. For production integrations,
          use <Link href="/docs/api/webhooks">developer webhooks</Link> for successful connections and poll this endpoint for failures. HTTP 200 does not imply connection success.
        </p>
      </section>
    </SingleEndpointReferencePage>
  );
}
