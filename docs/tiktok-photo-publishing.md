# TikTok photo titles and descriptions

For `POST /v1/posts`, use the following per-account request:

```json
{
  "platform_posts": [{
    "account_id": "YOUR_TIKTOK_ACCOUNT_ID",
    "caption": "Caption fallback",
    "media_ids": ["YOUR_UPLOADED_IMAGE_MEDIA_ID"],
    "platform_options": {
      "title": "News from Ennigerloh",
      "description": "Discover local news, events and stories.\n\n#Ennigerloh #Münsterland",
      "privacy_level": "SELF_ONLY"
    }
  }]
}
```

Replace the account and uploaded image IDs. `SELF_ONLY` is a private verification example; public posting requires an allowed privacy level returned by creator info.

For photos only:
- Optional `platform_options.title` becomes TikTok `post_info.title`, maximum 90 UTF-16 code units. Missing or empty titles are omitted.
- Nonempty `platform_options.description` becomes TikTok `post_info.description`, maximum 4,000 UTF-16 code units.
- If description is missing or empty, `caption` remains the description. Existing caption-only requests retain their outgoing payload; captions longer than 90 are now accepted up to the description limit.
- Text is preserved without trimming or truncation. JSON `\n` represents a newline; hashtags are ordinary description text. Final text folding and display are controlled by TikTok.
- Emoji outside the BMP count as two UTF-16 code units. Validation checks the same text sent to TikTok.
- Options inside `platform_posts[].platform_options` are flat, without a `tiktok` wrapper. The legacy `account_ids` shape retains its existing `platform_options.tiktok` nesting.

TikTok video caption mapping and validation are unchanged; these options only affect photo posts. Media uploads, privacy and interaction settings are unchanged.

Official specification: https://developers.tiktok.com/docs/en/content-posting-api-reference-photo-post
