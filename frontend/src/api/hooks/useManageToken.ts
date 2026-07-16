// ===================
// useManageToken.ts
// ===================

import { keepPreviousData, useQuery } from '@tanstack/react-query'
import { QUERY_STRATEGIES } from '@/core/api'
import { apiGet } from '../client'
import { manageResponseSchema } from '../types/event'

const MANAGE_PATH_PREFIX = '/m/'
const MANAGE_KEY_PREFIX = ['canary', 'manage'] as const

export type UseManageTokenParams = {
  cursor?: string
  limit?: number
  sourceIp?: string
  country?: string
  status?: string
  window?: string
}

function buildSearch(params: UseManageTokenParams | undefined): string {
  if (!params) {
    return ''
  }
  const sp = new URLSearchParams()
  if (params.cursor !== undefined && params.cursor.length > 0) {
    sp.set('cursor', params.cursor)
  }
  if (params.limit !== undefined) {
    sp.set('limit', String(params.limit))
  }
  if (params.sourceIp) {
    sp.set('source_ip', params.sourceIp)
  }
  if (params.country) {
    sp.set('country', params.country)
  }
  if (params.status) {
    sp.set('status', params.status)
  }
  if (params.window) {
    sp.set('window', params.window)
  }
  const query = sp.toString()
  return query.length > 0 ? `?${query}` : ''
}

export function useManageToken(manageId: string, params?: UseManageTokenParams) {
  const search = buildSearch(params)
  const path = `${MANAGE_PATH_PREFIX}${encodeURIComponent(manageId)}${search}`
  return useQuery({
    queryKey: [
      ...MANAGE_KEY_PREFIX,
      manageId,
      params?.cursor ?? null,
      params?.limit ?? null,
      params?.sourceIp ?? null,
      params?.country ?? null,
      params?.status ?? null,
      params?.window ?? null,
    ],
    queryFn: () => apiGet(path, manageResponseSchema),
    enabled: manageId.length > 0,
    placeholderData: keepPreviousData,
    ...QUERY_STRATEGIES.frequent,
  })
}
