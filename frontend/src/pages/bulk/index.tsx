// ===================
// index.tsx
// ===================

import { useMemo, useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import { toast } from 'sonner'
import {
  type CreateTokenInput,
  type TokenType,
  useBulkCreate,
  useTokenTypes,
} from '@/api'
import { Button, Halftone, Strip, StripItem, TextField } from '@/components'
import { getTurnstileSiteKey, Turnstile } from '@/core/turnstile'
import styles from './bulk.module.scss'

type AlertChannel = 'telegram' | 'webhook' | 'slack'

type BulkForm = {
  type: TokenType | ''
  alertChannel: AlertChannel
  telegramBot: string
  telegramChat: string
  webhookUrl: string
  slackWebhookUrl: string
  rows: string
}

const INITIAL: BulkForm = {
  type: '',
  alertChannel: 'telegram',
  telegramBot: '',
  telegramChat: '',
  webhookUrl: '',
  slackWebhookUrl: '',
  rows: '',
}

const MAX_ROWS = 50

type ParsedRow = { memo: string; filename?: string }

function parseRows(raw: string): ParsedRow[] {
  return raw
    .split('\n')
    .map((line) => line.trim())
    .filter((line) => line.length > 0)
    .map((line) => {
      const [memo, filename] = line.split(',').map((p) => p.trim())
      return filename ? { memo, filename } : { memo }
    })
}

function buildTokens(form: BulkForm, rows: ParsedRow[]): CreateTokenInput[] {
  if (form.type === '') {
    return []
  }
  const type = form.type
  return rows.map((row) => {
    const token: CreateTokenInput = {
      type,
      memo: row.memo,
      alert_channel: form.alertChannel,
    }
    if (row.filename) {
      token.filename = row.filename
    }
    if (form.alertChannel === 'telegram') {
      token.telegram_bot = form.telegramBot
      token.telegram_chat = form.telegramChat
    } else if (form.alertChannel === 'slack') {
      token.slack_webhook_url = form.slackWebhookUrl
    } else {
      token.webhook_url = form.webhookUrl
    }
    return token
  })
}

function downloadBlob(blob: Blob, filename: string): void {
  const url = URL.createObjectURL(blob)
  const anchor = document.createElement('a')
  anchor.href = url
  anchor.download = filename
  document.body.appendChild(anchor)
  anchor.click()
  anchor.remove()
  URL.revokeObjectURL(url)
}

export function Component(): React.ReactElement {
  const typesQuery = useTokenTypes()
  const bulk = useBulkCreate()
  const [form, setForm] = useState<BulkForm>(INITIAL)
  const fileRef = useRef<HTMLInputElement | null>(null)
  const turnstileSiteKey = useMemo(() => getTurnstileSiteKey(), [])

  const rows = useMemo(() => parseRows(form.rows), [form.rows])
  const overLimit = rows.length > MAX_ROWS

  function patch(next: Partial<BulkForm>): void {
    setForm((prev) => ({ ...prev, ...next }))
  }

  function handleFile(event: React.ChangeEvent<HTMLInputElement>): void {
    const file = event.target.files?.[0]
    if (!file) {
      return
    }
    const reader = new FileReader()
    reader.onload = () => {
      patch({ rows: String(reader.result ?? '') })
    }
    reader.readAsText(file)
  }

  function submit(event: React.FormEvent<HTMLFormElement>): void {
    event.preventDefault()
    if (form.type === '') {
      toast.error('Pick a species first')
      return
    }
    if (rows.length === 0) {
      toast.error('Add at least one row (one memo per line)')
      return
    }
    if (overLimit) {
      toast.error(`At most ${MAX_ROWS} tokens per batch`)
      return
    }
    const tokens = buildTokens(form, rows)
    bulk.mutate(tokens, {
      onSuccess: (result) => {
        downloadBlob(result.blob, 'canary-tokens.zip')
        toast.success(
          `Minted ${result.created} — ${result.failed} failed. Zip downloaded.`
        )
      },
      onError: () => {
        toast.error('Bulk mint failed — check your inputs and try again')
      },
    })
  }

  const descriptors = typesQuery.data ?? []

  return (
    <div className={styles.page}>
      <Strip>
        <StripItem label="FIELD STATION">canary</StripItem>
        <StripItem label="MODE">bulk intake</StripItem>
        <StripItem label="CAP" inverted>
          {MAX_ROWS}/batch
        </StripItem>
      </Strip>

      <header className={styles.hero}>
        <p className={styles.index}>BULK · INTAKE</p>
        <h1 className={styles.headline}>Mint a colony</h1>
        <p className={styles.purpose}>
          One alert channel, many specimens. One memo per line (optionally
          <code> memo, filename</code>), or upload a CSV. You get a single zip
          with every artifact plus a <code>manifest.json</code> of per-row
          status.
        </p>
        <Link to="/" className={styles.back}>
          ← single specimen intake
        </Link>
      </header>

      <Halftone density="sparse" height={18} />

      <form className={styles.form} onSubmit={submit} noValidate>
        <section className={styles.section}>
          <h2 className={styles.sectionTitle}>SPECIES</h2>
          <select
            className={styles.select}
            value={form.type}
            onChange={(e) => patch({ type: e.target.value as TokenType | '' })}
            aria-label="Token species"
          >
            <option value="">select a species…</option>
            {descriptors.map((d) => (
              <option key={d.type} value={d.type} disabled={!d.enabled}>
                {d.name}
              </option>
            ))}
          </select>
        </section>

        <section className={styles.section}>
          <h2 className={styles.sectionTitle}>ROUTE THE REPORT</h2>
          <select
            className={styles.select}
            value={form.alertChannel}
            onChange={(e) =>
              patch({ alertChannel: e.target.value as AlertChannel })
            }
            aria-label="Alert channel"
          >
            <option value="telegram">Telegram</option>
            <option value="webhook">Webhook</option>
            <option value="slack">Slack</option>
          </select>

          {form.alertChannel === 'telegram' ? (
            <div className={styles.subgrid}>
              <TextField
                index="A"
                label="BOT TOKEN"
                name="telegram_bot"
                value={form.telegramBot}
                onChange={(e) => patch({ telegramBot: e.target.value })}
              />
              <TextField
                index="B"
                label="CHAT ID"
                name="telegram_chat"
                value={form.telegramChat}
                onChange={(e) => patch({ telegramChat: e.target.value })}
              />
            </div>
          ) : form.alertChannel === 'slack' ? (
            <TextField
              index="A"
              label="SLACK INCOMING WEBHOOK URL"
              name="slack_webhook_url"
              type="url"
              value={form.slackWebhookUrl}
              placeholder="https://hooks.slack.com/services/T000/B000/XXXX"
              onChange={(e) => patch({ slackWebhookUrl: e.target.value })}
            />
          ) : (
            <TextField
              index="A"
              label="WEBHOOK URL"
              name="webhook_url"
              type="url"
              value={form.webhookUrl}
              placeholder="https://hooks.example.com/canary"
              onChange={(e) => patch({ webhookUrl: e.target.value })}
            />
          )}
        </section>

        <section className={styles.section}>
          <h2 className={styles.sectionTitle}>
            SPECIMENS
            <span className={styles.count} data-over={overLimit}>
              {rows.length}/{MAX_ROWS}
            </span>
          </h2>
          <textarea
            className={styles.textarea}
            value={form.rows}
            rows={10}
            placeholder={
              'Q4 bonuses on file-server\nlaptop-ceo, kubeconfig\nlaptop-cfo, kubeconfig'
            }
            onChange={(e) => patch({ rows: e.target.value })}
            aria-label="One memo per line, optionally memo, filename"
          />
          <div className={styles.rowTools}>
            <input
              ref={fileRef}
              className={styles.srOnly}
              type="file"
              accept=".csv,.txt,text/csv,text/plain"
              onChange={handleFile}
            />
            <Button
              type="button"
              variant="ghost"
              size="sm"
              onClick={() => fileRef.current?.click()}
            >
              upload CSV
            </Button>
            {form.rows ? (
              <Button
                type="button"
                variant="ghost"
                size="sm"
                onClick={() => patch({ rows: '' })}
              >
                clear
              </Button>
            ) : null}
          </div>
        </section>

        {turnstileSiteKey ? (
          <section className={styles.section}>
            <h2 className={styles.sectionTitle}>VERIFY</h2>
            <Turnstile siteKey={turnstileSiteKey} />
          </section>
        ) : null}

        <div className={styles.submitRow}>
          <p className={styles.note}>
            Best-effort: rows that fail validation are reported in the manifest;
            the rest are still minted.
          </p>
          <Button type="submit" size="lg" busy={bulk.isPending}>
            Mint {rows.length || ''} {rows.length === 1 ? 'token' : 'tokens'}
          </Button>
        </div>
      </form>

      <Strip align="left" border="top">
        <StripItem label="OUTPUT">zip · manifest.json + artifacts/</StripItem>
      </Strip>
    </div>
  )
}

Component.displayName = 'BulkIntake'
